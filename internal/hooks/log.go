package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"pr-manager/internal/store"
)

// actions.log (SPEC section 8.5): append-only JSONL, one object per
// command execution, every append and rotation guarded by
// actions.log.lock using the SPEC section 4 lockfile pattern (via
// store.Store.AcquireLock: O_EXCL, recorded PID, dead-PID breaking,
// live holder waited on up to the lock timeout). Rotation at 10 MB
// shifts .1/.2/.3 under the same lock; `pr-manager hooks log` reads the
// live file only.

// DefaultMaxLogBytes is the rotation threshold: when actions.log
// exceeds 10 MB at append time it rotates (SPEC section 8.5).
const DefaultMaxLogBytes = 10 << 20

// LogEntry is one actions.log record (SPEC section 8.5):
// {ts, event, pr_url, rendered_command, exit_code, timed_out,
// duration_ms, stdout_tail, stderr_tail, via}. These fields are the
// schema_version 1 shape `pr-manager hooks log --json` emits (via
// internal/hooks.LogEntry); additions must stay additive.
type LogEntry struct {
	Ts              time.Time `json:"ts"`
	Event           string    `json:"event"`
	PRURL           string    `json:"pr_url"`
	RenderedCommand string    `json:"rendered_command"`
	ExitCode        int       `json:"exit_code"`
	TimedOut        bool      `json:"timed_out"`
	DurationMs      int64     `json:"duration_ms"`
	StdoutTail      string    `json:"stdout_tail"`
	StderrTail      string    `json:"stderr_tail"`
	Via             string    `json:"via"`
	// Scope/Feature/Schedule are the SPEC-HOOKS-V2 section 4 run
	// record additions: the resolved run's scope ("global",
	// "feature", "pr"), its feature, and its schedule name
	// (stage (d); always "" in A4). The synthesised no-hooks
	// record carries scope "none". Keybinding records carry scope
	// "keybinding" (A7, D26) alongside via=keybinding; pre-A7
	// keybinding lines carry "". ReadTail normalizes a missing
	// scope on read (A9): scope "" with via=keybinding reads as
	// "keybinding", scope "" otherwise reads as "global".
	Scope    string `json:"scope,omitempty"`
	Feature  string `json:"feature,omitempty"`
	Schedule string `json:"schedule,omitempty"`
	// Outcome/Var/Command carry the SPEC-HOOKS-V2 D13 unset-var skip
	// record (A5): Outcome is "skipped_unset_var", Var is the first
	// missing referenced key, and Command is the unrendered template
	// (RenderedCommand stays empty — nothing was rendered or run).
	// Executed records leave all three empty, so pre-A5 log lines
	// keep their exact shape.
	Outcome string `json:"outcome,omitempty"`
	Var     string `json:"var,omitempty"`
	Command string `json:"command,omitempty"`
	// Kind/NotifyTitle/NotifyBody/RenderedNotifyTitle carry the
	// SPEC-ACTIONS section 4 notify contract (additive, A9):
	// command records emit none of them (byte-identical to the
	// pre-notify shape); notify records carry kind "notify", the
	// raw templates, and the effective rendered title.
	// RenderedCommand holds the rendered body for notify records.
	Kind                string `json:"kind,omitempty"`
	NotifyTitle         string `json:"notify_title,omitempty"`
	NotifyBody          string `json:"notify_body,omitempty"`
	RenderedNotifyTitle string `json:"rendered_notify_title,omitempty"`
	// Expired/Superseded carry the SPEC-HOOKS-V2 section 6 / D27
	// dropped-slot summary record (one per schedule per poll,
	// outcome "dropped"): slots dropped by the expiry filter and
	// older remaining due slots superseded by the latest. Not a
	// run — no rendered command. Zero on every executed record.
	Expired    int `json:"expired,omitempty"`
	Superseded int `json:"superseded,omitempty"`
	// Action carries the custom-action name on manual runs
	// (issue #26, SPEC 8.8): via="action" records only. Empty on
	// every daemon/test/keybinding record (byte-identical there).
	Action string `json:"action,omitempty"`
	// Source marks provenance beyond the run itself (issue #29):
	// "completion" on the daemon completion-notification record
	// (SPEC 8.8) so history can tell it from the action's own
	// notify record. Empty on every pre-existing record kind.
	Source string `json:"source,omitempty"`
}

// IsFiredNotification reports whether e is a successfully fired
// notification for history (issue #29): a notify-kind executed record
// whose notifier exited 0. Excludes command-kind records, failed or
// timed-out notifier attempts, every non-executed outcome, and
// hooks-test fires (owner saw those in the foreground).
func IsFiredNotification(e LogEntry) bool {
	return normalizeKind(e) == "notify" && e.Outcome == "" &&
		e.ExitCode == 0 && !e.TimedOut && e.Via != ViaHooksTest
}

// LogWriter appends LogEntries to one actions.log file under its
// lock. The daemon and `pr-manager hooks test --execute` each construct
// their own writer for the same path; the lockfile (not the writer
// instance) is what serialises them, including across rotation.
type LogWriter struct {
	// Path is the actions.log path. Its lock is Path+".lock".
	Path string
	// Store supplies lock timeout settings; nil means a default
	// store rooted at Path's directory. Rotations never depend on
	// Store.Dir matching Path's directory.
	Store *store.Store
	// MaxBytes is the rotation threshold; <= 0 means
	// DefaultMaxLogBytes.
	MaxBytes int64
	// Now supplies timestamps for entries with a zero Ts.
	Now func() time.Time
}

func (w *LogWriter) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func (w *LogWriter) maxBytes() int64 {
	if w.MaxBytes > 0 {
		return w.MaxBytes
	}
	return DefaultMaxLogBytes
}

func (w *LogWriter) lockStore() *store.Store {
	if w.Store != nil {
		return w.Store
	}
	return &store.Store{Dir: filepath.Dir(w.Path)}
}

// Append serialises entry as one JSON line and appends it to the log
// under the lock, rotating first when the live file already exceeds
// the threshold. A zero entry.Ts is stamped from Now. The append is
// fsynced before the lock is released, so a completed Append is
// durable audit trail.
func (w *LogWriter) Append(entry LogEntry) error {
	if w == nil || w.Path == "" {
		return errors.New("hooks: log writer with empty path")
	}
	if entry.Ts.IsZero() {
		entry.Ts = w.now()
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode actions.log entry: %w", err)
	}
	line = append(line, '\n')

	if err := os.MkdirAll(filepath.Dir(w.Path), 0o755); err != nil {
		return fmt.Errorf("create actions.log dir: %w", err)
	}
	release, err := w.lockStore().AcquireLock(w.Path)
	if err != nil {
		return fmt.Errorf("lock actions.log: %w", err)
	}
	defer func() { _ = release() }()

	if err := w.rotateLocked(); err != nil {
		return err
	}
	f, err := os.OpenFile(w.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open actions.log: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("append actions.log: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync actions.log: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close actions.log: %w", err)
	}
	return nil
}

// rotateLocked renames the live log to .1 (shifting .1->.2->.3,
// oldest deleted) when it exceeds the threshold. The caller must
// hold the lock, so no daemon/test append can race the renames.
func (w *LogWriter) rotateLocked() error {
	st, err := os.Stat(w.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat actions.log: %w", err)
	}
	if st.Size() <= w.maxBytes() {
		return nil
	}
	rotated := func(suffix string) string { return w.Path + suffix }
	removeIfExists := func(path string) error {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("rotate actions.log: remove %s: %w", path, err)
		}
		return nil
	}
	renameIfExists := func(from, to string) error {
		if err := os.Rename(from, to); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("rotate actions.log: rename %s to %s: %w", from, to, err)
		}
		return nil
	}
	if err := removeIfExists(rotated(".3")); err != nil {
		return err
	}
	if err := renameIfExists(rotated(".2"), rotated(".3")); err != nil {
		return err
	}
	if err := renameIfExists(rotated(".1"), rotated(".2")); err != nil {
		return err
	}
	if err := renameIfExists(w.Path, rotated(".1")); err != nil {
		return err
	}
	return nil
}

// readChunkSize is the reverse-scan window for ReadTail. A single
// line longer than the chunk is reassembled via the pending-fragment
// carry, so retained memory is O(chunk + longest line), never
// O(file size).
const readChunkSize = 32 * 1024

// normalizeScope resolves a decoded entry's effective scope (A9):
// a missing scope ("") reads as "keybinding" for pre-A7 keybinding
// lines (via=keybinding, no scope field) and as "global" otherwise.
// normalizeKind resolves a decoded entry's effective action kind
// (SPEC-ACTIONS A9): a missing kind ("") reads as "command".
func normalizeKind(e LogEntry) string {
	if e.Kind == "" {
		return "command"
	}
	return e.Kind
}

func normalizeScope(e LogEntry) string {
	if e.Scope != "" {
		return e.Scope
	}
	if e.Via == ViaKeybinding {
		return "keybinding"
	}
	return "global"
}

// LogFilter narrows ReadTailFiltered: empty fields match everything.
type LogFilter struct {
	PRURL   string
	Scope   string // normalized scope: global|feature|pr|keybinding|none
	Feature string
	Kind    string    // normalized kind: command|notify (empty = any)
	Since   time.Time // entries with Ts before Since are excluded (zero = any)
}

// ReadTail returns the last n log entries matching prURL (all entries
// when prURL is "") in chronological order, reading the file by
// reverse-chunked scanning from EOF: it seeks backwards chunk by
// chunk and stops as soon as n matching entries are found, never
// loading the whole file and never shelling out to grep. Unparseable
// lines and empty lines are skipped (the log is append-only and
// lock-guarded, so malformed lines mean owner tampering or a torn
// final write; either way they are not entries). A missing file
// reads as an empty log.
func ReadTail(path, prURL string, n int) ([]LogEntry, error) {
	return ReadTailFiltered(path, LogFilter{PRURL: prURL}, n)
}

// ReadTailFiltered is ReadTail with scope/feature filters (A9).
// Every returned entry's Scope is normalized (see normalizeScope),
// so a legacy line with no scope field reads back as its effective
// scope. The scan still stops after n matching entries, newest
// first internally, chronological on return.
// n < 0 means all matching entries; n == 0 is an error.
func ReadTailFiltered(path string, filter LogFilter, n int) ([]LogEntry, error) {
	if n == 0 {
		return nil, fmt.Errorf("hooks log: tail count must be positive, got %d", n)
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []LogEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open actions.log: %w", err)
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat actions.log: %w", err)
	}
	size := st.Size()
	if size == 0 {
		return []LogEntry{}, nil
	}
	// endsWithNewline decides whether the final split fragment is a
	// real (unterminated) last line or the empty tail after \n.
	lastByte := make([]byte, 1)
	if _, err := f.ReadAt(lastByte, size-1); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read actions.log tail: %w", err)
	}
	endsWithNewline := lastByte[0] == '\n'

	found := []LogEntry{} // newest first, reversed at the end
	var pending []byte    // head fragment of the read suffix, completed by earlier chunks
	pos := size
	first := true
	for pos > 0 && (n < 0 || len(found) < n) {
		readSize := int64(readChunkSize)
		if readSize > pos {
			readSize = pos
		}
		pos -= readSize
		chunk := make([]byte, readSize)
		got, err := f.ReadAt(chunk, pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read actions.log at %d: %w", pos, err)
		}
		chunk = chunk[:got]
		combined := append(chunk, pending...)
		parts := bytes.Split(combined, []byte{'\n'})

		var complete [][]byte
		if pos == 0 {
			// Reached BOF: every fragment is a complete line.
			complete = parts
			pending = nil
		} else {
			// parts[0] continues into the next-earlier chunk.
			pending = parts[0]
			complete = parts[1:]
		}
		if first {
			first = false
			if endsWithNewline && len(complete) > 0 {
				complete = complete[:len(complete)-1]
			}
		}
		for i := len(complete) - 1; i >= 0 && (n < 0 || len(found) < n); i-- {
			line := bytes.TrimSpace(complete[i])
			if len(line) == 0 {
				continue
			}
			var entry LogEntry
			if err := json.Unmarshal(line, &entry); err != nil {
				continue
			}
			entry.Scope = normalizeScope(entry)
			entry.Kind = normalizeKind(entry)
			if filter.PRURL != "" && entry.PRURL != filter.PRURL {
				continue
			}
			if filter.Scope != "" && entry.Scope != filter.Scope {
				continue
			}
			if filter.Feature != "" && entry.Feature != filter.Feature {
				continue
			}
			if filter.Kind != "" && entry.Kind != filter.Kind {
				continue
			}
			if !filter.Since.IsZero() && entry.Ts.Before(filter.Since) {
				continue
			}
			found = append(found, entry)
		}
	}

	// newest-first -> chronological
	out := make([]LogEntry, len(found))
	for i, e := range found {
		out[len(found)-1-i] = e
	}
	return out, nil
}

// LogPath returns dir's actions.log path (the same file
// store.Store.ActionsLogPath names).
func LogPath(dir string) string { return filepath.Join(dir, "actions.log") }
