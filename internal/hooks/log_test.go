package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pr-manager/internal/store"
)

// Task 9 actions.log tests (SPEC section 8.5): append + reverse-chunk
// tail (filter, chunk-boundary lines, no trailing newline), and
// rotation under the lock with concurrent daemon-style and
// hooks-test-style writers never corrupting a line.

const (
	logPR7002 = "https://github.com/delightiq/diq-backend/pull/7002"
	logPR7003 = "https://github.com/delightiq/diq-backend/pull/7003"
)

func logEntry(i int, prURL, marker string) LogEntry {
	return LogEntry{
		Ts:    time.Date(2026, 12, 11, 12, 0, i, 0, time.UTC),
		Event: "ci_failed", PRURL: prURL, RenderedCommand: marker,
		ExitCode: 0, DurationMs: int64(i), Via: ViaDaemon,
	}
}

func writeLogLines(t *testing.T, path string, entries []LogEntry) {
	t.Helper()
	var b strings.Builder
	for _, e := range entries {
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write log fixture: %v", err)
	}
}

func TestReadTailLastNAndPRFilter(t *testing.T) {
	dir := t.TempDir()
	path := LogPath(dir)
	var entries []LogEntry
	for i := 0; i < 10; i++ {
		pr := logPR7002
		if i%2 == 1 {
			pr = logPR7003
		}
		entries = append(entries, logEntry(i, pr, fmt.Sprintf("cmd-%02d", i)))
	}
	writeLogLines(t, path, entries)

	got, err := ReadTail(path, "", 3)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(got) != 3 || got[0].RenderedCommand != "cmd-07" || got[2].RenderedCommand != "cmd-09" {
		t.Fatalf("tail 3 = %+v, want cmd-07..cmd-09 chronological", got)
	}

	got, err = ReadTail(path, logPR7002, 2)
	if err != nil {
		t.Fatalf("ReadTail filter: %v", err)
	}
	if len(got) != 2 || got[0].RenderedCommand != "cmd-06" || got[1].RenderedCommand != "cmd-08" {
		t.Fatalf("filtered tail = %+v, want cmd-06, cmd-08", got)
	}

	// tail larger than the file returns everything, oldest first.
	got, err = ReadTail(path, "", 500)
	if err != nil {
		t.Fatalf("ReadTail big: %v", err)
	}
	if len(got) != 10 || got[0].RenderedCommand != "cmd-00" {
		t.Fatalf("tail 500 = %d entries starting %+v, want all 10", len(got), got)
	}

	if _, err := ReadTail(path, "", 0); err == nil {
		t.Errorf("ReadTail n=0 succeeded, want error")
	}
}

func TestReadTailMissingFileIsEmpty(t *testing.T) {
	got, err := ReadTail(filepath.Join(t.TempDir(), "actions.log"), "", 5)
	if err != nil {
		t.Fatalf("ReadTail missing: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d entries for missing log, want 0", len(got))
	}
}

func TestReadTailAcrossChunkBoundaries(t *testing.T) {
	// Lines far longer than the 32 KiB read chunk force the
	// pending-fragment reassembly; also cover a missing final newline.
	dir := t.TempDir()
	path := LogPath(dir)
	long := strings.Repeat("x", 70000)
	entries := []LogEntry{
		logEntry(1, logPR7002, "first"),
		logEntry(2, logPR7003, "long-"+long),
		logEntry(3, logPR7002, "last"),
	}
	writeLogLines(t, path, entries)
	// Strip the final newline.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.WriteFile(path, data[:len(data)-1], 0o644); err != nil {
		t.Fatalf("rewrite fixture: %v", err)
	}

	got, err := ReadTail(path, "", 2)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2 (long + last)", len(got))
	}
	if got[0].RenderedCommand != "long-"+long {
		t.Errorf("long entry reassembled wrongly (len %d, want %d)", len(got[0].RenderedCommand), len(long)+5)
	}
	if got[1].RenderedCommand != "last" {
		t.Errorf("last entry = %q, want %q (unterminated final line)", got[1].RenderedCommand, "last")
	}

	got, err = ReadTail(path, logPR7002, 10)
	if err != nil {
		t.Fatalf("ReadTail filter: %v", err)
	}
	if len(got) != 2 || got[0].RenderedCommand != "first" || got[1].RenderedCommand != "last" {
		t.Fatalf("filtered = %d entries, want first+last", len(got))
	}
}

func TestRotationShiftsUnderThreshold(t *testing.T) {
	dir := t.TempDir()
	path := LogPath(dir)
	// Pre-existing live log over the (test) threshold, plus sentinels
	// in .1/.2/.3, prove the shift: .3 deleted, .2->.3, .1->.2,
	// live->.1, fresh live holds only the new entry.
	live := strings.Repeat("live-line\n", 200) // 2000 bytes > 1024 threshold
	mk := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	mk("actions.log", live)
	mk("actions.log.1", "sentinel-1\n")
	mk("actions.log.2", "sentinel-2\n")
	mk("actions.log.3", "sentinel-3\n")

	w := &LogWriter{Path: path, MaxBytes: 1024}
	if err := w.Append(logEntry(1, logPR7002, "fresh")); err != nil {
		t.Fatalf("Append: %v", err)
	}
	readFile := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(data)
	}
	if got := readFile("actions.log.3"); got != "sentinel-2\n" {
		t.Errorf(".3 = %q, want old .2 sentinel", got)
	}
	if got := readFile("actions.log.2"); got != "sentinel-1\n" {
		t.Errorf(".2 = %q, want old .1 sentinel", got)
	}
	if got := readFile("actions.log.1"); got != live {
		t.Errorf(".1 is not the rotated live log (%d bytes)", len(got))
	}
	entries, err := ReadTail(path, "", 10)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	if len(entries) != 1 || entries[0].RenderedCommand != "fresh" {
		t.Fatalf("fresh live log = %+v, want only the new entry", entries)
	}
	// The lockfile is released after Append.
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Errorf("actions.log.lock remains after Append (stat err=%v)", err)
	}
}

func TestConcurrentAppendsAndRotationsNeverCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := LogPath(dir)
	newStore := func() *store.Store {
		s, err := store.New(dir)
		if err != nil {
			t.Fatalf("store.New: %v", err)
		}
		// Same-process writers serialise on the lockfile (holder PID
		// is this process, alive until released); give waiters room.
		s.LockTimeout = 30 * time.Second
		s.LockPollInterval = time.Millisecond
		return s
	}
	// Daemon-style and hooks-test-style writers: separate LogWriter
	// (and store) instances for the same path, appends interleaved
	// from goroutines, threshold small enough to force rotations.
	daemonWriter := &LogWriter{Path: path, Store: newStore(), MaxBytes: 4096}
	testWriter := &LogWriter{Path: path, Store: newStore(), MaxBytes: 4096}

	const writers = 4
	const perWriter = 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			writer := daemonWriter
			via := ViaDaemon
			if w%2 == 1 {
				writer = testWriter
				via = ViaHooksTest
			}
			for i := 0; i < perWriter; i++ {
				e := logEntry(i, logPR7002, fmt.Sprintf("w%d-%02d-%s", w, i, strings.Repeat("y", 120)))
				e.Via = via
				if err := writer.Append(e); err != nil {
					errs <- fmt.Errorf("writer %d append %d: %w", w, i, err)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Every retained line in live + .1/.2/.3 must parse whole: a torn
	// or interleaved append (or a rotation racing an append) would
	// produce at least one unparseable line or fused marker.
	retained := map[string]bool{}
	total := 0
	for _, name := range []string{"actions.log", "actions.log.1", "actions.log.2", "actions.log.3"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if line == "" {
				continue
			}
			var e LogEntry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatalf("%s has corrupt line %q: %v", name, line[:min(len(line), 80)], err)
			}
			if e.Via != ViaDaemon && e.Via != ViaHooksTest {
				t.Fatalf("%s entry via = %q", name, e.Via)
			}
			if retained[e.RenderedCommand] {
				t.Fatalf("duplicate retained entry %q", e.RenderedCommand[:20])
			}
			retained[e.RenderedCommand] = true
			total++
		}
	}
	if total == 0 {
		t.Fatal("no retained entries after concurrent appends")
	}
	// Rotations happened (total written ~22 KB > 4 KiB threshold),
	// .1 must exist; retained count is bounded by what fits live+.1-.3.
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Errorf("actions.log.1 missing after rotations: %v", err)
	}
	t.Logf("retained %d of %d appended entries across live+.1+.2+.3", total, writers*perWriter)
}

func TestAppendToUnwritablePathErrors(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	w := &LogWriter{Path: filepath.Join(blocker, "sub", "actions.log")}
	if err := w.Append(logEntry(1, logPR7002, "x")); err == nil {
		t.Errorf("Append under a regular file succeeded, want error")
	}
}

func TestDefaultRotationThresholdIs10MiB(t *testing.T) {
	if DefaultMaxLogBytes != 10<<20 {
		t.Fatalf("DefaultMaxLogBytes = %d, want 10 MiB (SPEC section 8.5)", DefaultMaxLogBytes)
	}
}
