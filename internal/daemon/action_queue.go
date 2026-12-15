package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// Manual-action queue (issue #26, SPEC 8.8): writers (TUI/CLI)
// snapshot-render a custom action at confirm/enqueue time and drop
// one JSON file per run into <config-dir>/action-queue/ (atomic
// write, 0600 — entries carry rendered plaintext incl. var values).
// The daemon drains the queue at the start of every poll cycle,
// executes each snapshot verbatim through the hooks runner's
// pre-rendered seam, logs it (via="action"), and only then removes
// the file. Both daemon binaries share this format via this package.

// QueueMaxAge bounds how long a queued entry may wait: older entries
// are dropped unexecuted at drain (outcome "expired", logged).
const QueueMaxAge = 24 * time.Hour

// Queue entry types.
const (
	QueueEntryRun  = "run"
	QueueEntrySkip = "skip"
)

// QueuedAction is one enqueue-time snapshot (or skip-marker) in the
// action queue. The daemon re-resolves nothing: rendered payload,
// raw template, full event context, resolved var values (rendered
// strings), and effective timeout all freeze here.
type QueuedAction struct {
	SchemaVersion int       `json:"schema_version"`
	Type          string    `json:"type"` // run|skip
	Action        string    `json:"action"`
	Level         string    `json:"level"` // global|feature|pr (winning level)
	On            string    `json:"on"`    // pr|feature
	EnqueuedAt    time.Time `json:"enqueued_at"`

	Kind            string `json:"kind,omitempty"`    // command|notify (run entries)
	Command         string `json:"command,omitempty"` // raw command template
	RenderedCommand string `json:"rendered_command,omitempty"`
	NotifyTitle     string `json:"notify_title,omitempty"` // raw templates
	NotifyBody      string `json:"notify_body,omitempty"`
	RenderedTitle   string `json:"rendered_title,omitempty"` // effective title
	RenderedBody    string `json:"rendered_body,omitempty"`
	TimeoutSeconds  int    `json:"timeout_seconds,omitempty"`

	PRURL   string `json:"pr_url,omitempty"`
	Feature string `json:"feature,omitempty"`

	Context engine.EventContext `json:"context"`
	Vars    map[string]string   `json:"vars,omitempty"`

	// Skip-marker fields (type=skip only): the outcome the daemon
	// logs at drain, and the first missing var when unset.
	Outcome string `json:"outcome,omitempty"` // skipped_unset_var|skipped_empty
	Var     string `json:"var,omitempty"`
}

// VarMap rebuilds the runner var set from the snapshot's resolved
// string values (env-form commands expand from these at run time).
func (q QueuedAction) VarMap() store.VarMap {
	if len(q.Vars) == 0 {
		return store.VarMap{}
	}
	out := make(store.VarMap, len(q.Vars))
	for k, v := range q.Vars {
		out[k] = store.StringNode(v)
	}
	return out
}

// QueueDir returns the action-queue directory for a config dir.
func QueueDir(configDir string) string { return filepath.Join(configDir, "action-queue") }

// EnqueueAction writes one queue entry atomically (0600). The file
// name sorts by enqueue time, then carries a random suffix so
// concurrent writers never collide; drain order itself is defined
// by (enqueued_at, action name), not file name.
func EnqueueAction(configDir string, e QueuedAction) error {
	if e.SchemaVersion == 0 {
		e.SchemaVersion = 1
	}
	if e.EnqueuedAt.IsZero() {
		e.EnqueuedAt = time.Now().UTC()
	}
	data, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode queued action: %w", err)
	}
	dir := QueueDir(configDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create action queue dir: %w", err)
	}
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Errorf("queue entry suffix: %w", err)
	}
	name := fmt.Sprintf("%s-%s-%s.json",
		e.EnqueuedAt.UTC().Format("20060102T150405.000000Z"),
		e.Action, hex.EncodeToString(suffix[:]))
	tmp, err := os.OpenFile(filepath.Join(dir, name+".tmp"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("create queue entry: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write queue entry: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync queue entry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close queue entry: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("rename queue entry: %w", err)
	}
	return nil
}

// QueuedEntry is one decoded queue file with its path.
type QueuedEntry struct {
	Path   string
	Action QueuedAction
}

// ListQueuedActions reads the queue, oldest first (enqueued_at,
// then action name). Undecodable files are reported in badPaths
// (the daemon logs and drops them at drain; doctor surfaces them).
func ListQueuedActions(configDir string) (entries []QueuedEntry, badPaths []string, err error) {
	dir := QueueDir(configDir)
	items, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("read action queue: %w", err)
	}
	for _, item := range items {
		if item.IsDir() || !strings.HasSuffix(item.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, item.Name())
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			badPaths = append(badPaths, path)
			continue
		}
		var e QueuedAction
		if jerr := json.Unmarshal(data, &e); jerr != nil {
			badPaths = append(badPaths, path)
			continue
		}
		entries = append(entries, QueuedEntry{Path: path, Action: e})
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i].Action, entries[j].Action
		if !a.EnqueuedAt.Equal(b.EnqueuedAt) {
			return a.EnqueuedAt.Before(b.EnqueuedAt)
		}
		return a.Action < b.Action
	})
	return entries, badPaths, nil
}

// DrainActionQueue executes every queued entry in order and
// removes each file only after its actions.log record is written.
// now bounds expiry (QueueMaxAge). logf receives daemon.log-ready
// lines (nil discards). A tracking decode failure leaves entries
// queued (retried next cycle; expiry still bounds them).
func DrainActionQueue(ctx context.Context, st *store.Store, runner *hooks.Runner, now time.Time, logf func(string)) {
	if ctx == nil {
		ctx = context.Background()
	}
	if logf == nil {
		logf = func(string) {}
	}
	if st == nil || runner == nil {
		return
	}
	entries, badPaths, err := ListQueuedActions(st.Dir)
	if err != nil {
		logf(fmt.Sprintf("action queue: %v", err))
		return
	}
	// Sweep orphan temps even when the queue is otherwise empty:
	// a writer killed mid-write may leave only a .tmp behind.
	sweepStaleQueueTemps(st.Dir, now.Add(-time.Hour))
	if len(entries) == 0 && len(badPaths) == 0 {
		return
	}
	tr, trErr := loadTrackingForDrain(st)
	if trErr != nil {
		// Keep everything queued (incl. undecodable files) until
		// tracking reads again — dropping is irreversible.
		logf(fmt.Sprintf("action queue: cannot read tracking (%v); %d entries stay queued", trErr, len(entries)))
		return
	}
	for _, p := range badPaths {
		logf(fmt.Sprintf("action queue: dropping undecodable entry %s", p))
		_ = os.Remove(p)
	}
	writer := &hooks.LogWriter{Path: hooks.LogPath(st.Dir), Store: st, Now: func() time.Time { return now }}
	for _, entry := range entries {
		q := entry.Action
		if ctx.Err() != nil {
			logf(fmt.Sprintf("action queue: shutdown requested; %s stays queued", q.Action))
			return
		}
		remove := func() { _ = os.Remove(entry.Path) }
		// Outcome precedence at drain: stale > expired > skip.
		stale := queuedActionStale(tr, q)
		switch {
		case stale:
			if writeActionLog(writer, q, hooks.LogEntry{
				Outcome: "stale_snapshot", ExitCode: hooks.ExitCodeNotRun,
			}, now, logf) {
				remove()
			}
		case now.Sub(q.EnqueuedAt) > QueueMaxAge:
			if writeActionLog(writer, q, hooks.LogEntry{
				Outcome: "expired", ExitCode: hooks.ExitCodeNotRun,
			}, now, logf) {
				remove()
			}
		case q.Type == QueueEntrySkip:
			if writeActionLog(writer, q, hooks.LogEntry{
				Outcome: q.Outcome, Var: q.Var, Command: q.Command,
				ExitCode: hooks.ExitCodeNotRun,
			}, now, logf) {
				remove()
			}
		default:
			result := executeQueued(ctx, runner, q)
			if strings.Contains(result.Error, "log append") {
				// The run already executed: consuming the entry
				// (never re-executing) beats a lost audit only
				// when logged loudly — daemon.log carries the gap.
				logf(fmt.Sprintf("action queue: WARNING %q executed but its actions.log append failed (%s); entry consumed, not re-run", q.Action, result.Error))
			}
			notifyActionCompletion(ctx, runner, writer, q, result, logf)
			remove()
		}
	}
}

// executeQueued runs one snapshot verbatim via the pre-rendered seam.
func executeQueued(ctx context.Context, runner *hooks.Runner, q QueuedAction) hooks.CommandResult {
	ectx := q.Context
	if ectx.Event == "" {
		ectx.Event = engine.EventAction
	}
	vars := q.VarMap()
	if q.Kind == "notify" {
		return runner.RunRenderedNotify(ctx, q.NotifyTitle, q.NotifyBody,
			q.RenderedTitle, q.RenderedBody, ectx,
			hooks.ViaAction, q.Level, q.Feature, q.Action, vars)
	}
	return runner.RunRenderedCommand(ctx, q.Command, q.RenderedCommand, ectx,
		q.TimeoutSeconds, hooks.ViaAction, q.Level, q.Feature, q.Action, vars)
}

// notifyActionCompletion sends the daemon completion notification
// (SPEC 8.8, issue #29): command-kind always (completion and
// failure); notify-kind only on failure. A successfully fired
// completion notification appends one actions.log record
// (source=completion) before the queue entry is removed; a failed
// fire gets only a daemon-log line.
func notifyActionCompletion(ctx context.Context, runner *hooks.Runner, writer *hooks.LogWriter, q QueuedAction, result hooks.CommandResult, logf func(string)) {
	// A log-append-only error after a successful run is not a
	// run failure (no spurious failure notification).
	failed := result.TimedOut || result.ExitCode != 0 ||
		(result.Error != "" && !strings.Contains(result.Error, "log append"))
	if q.Kind == "notify" && !failed {
		return
	}
	detail := fmt.Sprintf("exit %d", result.ExitCode)
	if result.TimedOut {
		detail = "timed out"
	} else if result.Error != "" {
		detail = "failed: " + result.Error
	}
	body := fmt.Sprintf("action %q finished (%s)", q.Action, detail)
	title := "pr-manager action " + q.Action
	start := time.Now()
	code, errText := runner.Notify(ctx, q.Context, q.VarMap(), q.Level, title, body)
	if errText != "" {
		logf(fmt.Sprintf("action queue: completion notification for %q failed: %s", q.Action, errText))
		return
	}
	if code != 0 {
		logf(fmt.Sprintf("action queue: completion notification for %q failed: exit %d", q.Action, code))
		return
	}
	if writer == nil {
		return
	}
	entry := hooks.LogEntry{
		Ts:    time.Now().UTC(), // real fire time, not the fixed drain now
		Event: string(engine.EventAction), PRURL: q.PRURL,
		Kind: "notify", Source: "completion",
		NotifyTitle: title, NotifyBody: body,
		RenderedNotifyTitle: title, RenderedCommand: body,
		ExitCode: 0, DurationMs: time.Since(start).Milliseconds(),
		Via: hooks.ViaAction, Scope: q.Level, Feature: q.Feature, Action: q.Action,
	}
	if err := writer.Append(entry); err != nil {
		logf(fmt.Sprintf("action queue: WARNING completion notification for %q fired but its actions.log append failed (%v); entry consumed, not re-run", q.Action, err))
	}
}

// sweepStaleQueueTemps removes crash-orphaned `<name>.json.tmp`
// files older than before (rendered plaintext must not sit in the
// queue dir forever; fresh temps may belong to a live writer).
func sweepStaleQueueTemps(configDir string, before time.Time) {
	items, err := os.ReadDir(QueueDir(configDir))
	if err != nil {
		return
	}
	for _, item := range items {
		if item.IsDir() || !strings.HasSuffix(item.Name(), ".tmp") {
			continue
		}
		if info, serr := item.Info(); serr == nil && info.ModTime().Before(before) {
			_ = os.Remove(filepath.Join(QueueDir(configDir), item.Name()))
		}
	}
}

// writeActionLog appends one via="action" record for a non-executed
// entry outcome (stale/expired/skip-marker). It reports whether the
// record landed; on failure the caller keeps the entry queued.
func writeActionLog(writer *hooks.LogWriter, q QueuedAction, entry hooks.LogEntry, now time.Time, logf func(string)) bool {
	entry.Ts = now
	entry.Event = string(engine.EventAction)
	entry.PRURL = q.PRURL
	entry.Via = hooks.ViaAction
	entry.Scope = q.Level
	entry.Feature = q.Feature
	entry.Action = q.Action
	if entry.Command == "" {
		entry.Command = q.Command
	}
	if q.Kind == "notify" {
		entry.Kind = "notify"
		entry.NotifyTitle = q.NotifyTitle
		entry.NotifyBody = q.NotifyBody
	}
	if err := writer.Append(entry); err != nil {
		logf(fmt.Sprintf("action queue: log %q outcome %s: %v (entry kept queued)", q.Action, entry.Outcome, err))
		return false
	}
	return true
}

func loadTrackingForDrain(st *store.Store) (store.Tracking, error) {
	f, err := st.LoadTracking()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Tracking{TrackingVersion: 1}, nil
		}
		return store.Tracking{}, err
	}
	tr, _, err := store.DecodeTrackingTolerant(f)
	return tr, err
}

// queuedActionStale reports whether the entry's row is gone or
// archived: untracked or archived between enqueue and drain skips
// the run (stale_snapshot), never executes against a ghost row.
func queuedActionStale(tr store.Tracking, q QueuedAction) bool {
	for _, feat := range tr.Features {
		if feat.Name != q.Feature {
			continue
		}
		if feat.Archived {
			return true
		}
		if q.PRURL == "" {
			return false
		}
		for _, pr := range feat.PRs {
			if pr.URL == q.PRURL {
				return false
			}
		}
		return true
	}
	return true
}
