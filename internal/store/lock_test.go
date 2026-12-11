package store

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Acceptance: a lock with a dead PID is broken; a live PID's lock is waited
// on and never broken (sleep-safe, SPEC section 4).
func TestDeadPIDLockIsBroken(t *testing.T) {
	s := newTestStore(t)
	s.LockTimeout = 2 * time.Second
	writeTestFile(t, s.TrackingPath(), trackingSample)

	lockPath := s.TrackingPath() + ".lock"
	dead := deadPID(t)
	old := time.Now().Add(-time.Hour)
	writeTestFile(t, lockPath, fmt.Sprintf("pid: %d\ntimestamp: %s\n", dead, old.Format(time.RFC3339)))

	start := time.Now()
	lock, err := s.acquireLock(s.TrackingPath())
	if err != nil {
		t.Fatalf("acquire over dead-PID lock: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("breaking a dead-PID lock took %s, want it prompt", elapsed)
	}
	content := readTestFile(t, lockPath)
	if !strings.Contains(content, fmt.Sprintf("pid: %d\n", os.Getpid())) {
		t.Errorf("new lockfile does not carry our pid:\n%s", content)
	}
	if !strings.Contains(content, "timestamp: ") {
		t.Errorf("new lockfile does not carry a timestamp:\n%s", content)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lockfile still exists after Release (stat err = %v)", err)
	}
}

func TestLivePIDLockIsWaitedOnThenTimesOut(t *testing.T) {
	s := newTestStore(t)
	s.LockTimeout = 300 * time.Millisecond
	s.LockPollInterval = 10 * time.Millisecond
	writeTestFile(t, s.TrackingPath(), trackingSample)

	// Our own PID is alive by definition.
	lockPath := s.TrackingPath() + ".lock"
	held := fmt.Sprintf("pid: %d\ntimestamp: %s\ntoken: heldbytest\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	writeTestFile(t, lockPath, held)
	// Even an ancient live lock must not be broken (macOS sleep/wake safety).
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	start := time.Now()
	_, err := s.acquireLock(s.TrackingPath())
	elapsed := time.Since(start)
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("acquire over live lock: err = %v, want ErrLockTimeout", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("pid %d", os.Getpid())) {
		t.Errorf("timeout error %q does not name the holder pid", err)
	}
	if elapsed < 300*time.Millisecond {
		t.Errorf("gave up after %s, want it to wait the full 300ms timeout", elapsed)
	}
	if elapsed > 5*time.Second {
		t.Errorf("waited %s, far beyond the 300ms timeout", elapsed)
	}
	if got := readTestFile(t, lockPath); got != held {
		t.Errorf("live lock was broken/modified:\n%s", got)
	}

	// And a full tracking write under a live lock fails cleanly, changing
	// nothing.
	err = s.MutateTracking(setSelfReviewedAt(pr7002URL, time.Now()))
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("MutateTracking under live lock: err = %v, want ErrLockTimeout", err)
	}
	if got := readTestFile(t, s.TrackingPath()); got != trackingSample {
		t.Errorf("tracking.yaml changed despite lock timeout")
	}
}

func TestUnparseableLockBreaking(t *testing.T) {
	t.Run("old unparseable lock is broken", func(t *testing.T) {
		s := newTestStore(t)
		s.LockTimeout = 2 * time.Second
		writeTestFile(t, s.TrackingPath(), trackingSample)
		lockPath := s.TrackingPath() + ".lock"
		writeTestFile(t, lockPath, "garbage, no pid here\n")
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(lockPath, old, old); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
		lock, err := s.acquireLock(s.TrackingPath())
		if err != nil {
			t.Fatalf("acquire over old unparseable lock: %v", err)
		}
		if err := lock.Release(); err != nil {
			t.Fatalf("Release: %v", err)
		}
	})

	t.Run("fresh unparseable lock is not broken instantly", func(t *testing.T) {
		// A just-created lockfile is momentarily empty before the holder
		// writes its PID; breaking it instantly would break live locks.
		// With a timeout shorter than the grace period we must time out
		// and leave the file alone.
		s := newTestStore(t)
		s.LockTimeout = 300 * time.Millisecond
		s.LockPollInterval = 10 * time.Millisecond
		writeTestFile(t, s.TrackingPath(), trackingSample)
		lockPath := s.TrackingPath() + ".lock"
		writeTestFile(t, lockPath, "")
		_, err := s.acquireLock(s.TrackingPath())
		if !errors.Is(err, ErrLockTimeout) {
			t.Fatalf("acquire over fresh empty lock: err = %v, want ErrLockTimeout", err)
		}
		if _, statErr := os.Stat(lockPath); statErr != nil {
			t.Errorf("fresh lockfile was removed: %v", statErr)
		}
	})
}

func TestLockReleaseDoesNotRemoveSuccessorLock(t *testing.T) {
	s := newTestStore(t)
	lock, err := s.acquireLock(s.TrackingPath())
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	lockPath := s.TrackingPath() + ".lock"

	// Simulate our lock having been broken and re-acquired by someone else.
	replacement := "pid: 424242\ntimestamp: 2026-12-11T00:00:00Z\ntoken: successor\n"
	writeTestFile(t, lockPath, replacement)
	if err := lock.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if got := readTestFile(t, lockPath); got != replacement {
		t.Errorf("Release removed a successor's lock:\n%s", got)
	}
}

// Acceptance: concurrent writers serialise on the lockfile and no update
// is lost.
func TestConcurrentTrackingWritersSerialise(t *testing.T) {
	s := newTestStore(t)
	s.LockTimeout = 15 * time.Second
	s.LockPollInterval = 5 * time.Millisecond

	const n = 8
	var sample strings.Builder
	sample.WriteString("tracking_version: 1\nfeatures:\n  - name: Concurrent\n    archived: false\n    prs:\n")
	urls := make([]string, n)
	base := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		urls[i] = fmt.Sprintf("https://github.com/delightiq/diq-backend/pull/%d", 7000+i)
		fmt.Fprintf(&sample, "      - url: %s\n        stack: %d\n", urls[i], i+1)
	}
	writeTestFile(t, s.TrackingPath(), sample.String())

	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ts := base.Add(time.Duration(i) * time.Hour)
			errs[i] = s.MutateTracking(setSelfReviewedAt(urls[i], ts))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}

	// Every writer's mutation landed exactly once: no lost updates, file
	// still parses.
	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking after concurrent writes: %v", err)
	}
	for i, url := range urls {
		want := base.Add(time.Duration(i) * time.Hour).Format(time.RFC3339)
		if got := prSelfReviewedAt(t, loaded.Doc(), url); got != want {
			t.Errorf("PR %s self_reviewed_at = %s, want %s (lost update?)", url, got, want)
		}
	}
	assertNoLeftovers(t, s.Dir)
}
