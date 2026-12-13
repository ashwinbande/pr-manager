package daemon

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"

	"pr-manager/internal/store"
)

// Issue #6: Manager.Poll queues a poll via SIGUSR1 to the pidfile
// PID, distinguishing not-running (missing/unparseable/stale/died)
// from other signal failures. Fakes ride PIDAliveFunc/SignalFunc.

func pollTestManager(t *testing.T) (*Manager, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	return &Manager{Store: st}, st
}

func seedPIDFile(t *testing.T, st *store.Store, pid int) {
	t.Helper()
	if err := os.WriteFile(st.DaemonPIDPath(), []byte(fmt.Sprintf("%d\n", pid)), 0o644); err != nil {
		t.Fatalf("seed pidfile: %v", err)
	}
}

func recordingSignaler(calls *[][2]int, err error) func(int, syscall.Signal) error {
	return func(pid int, sig syscall.Signal) error {
		*calls = append(*calls, [2]int{pid, int(sig)})
		return err
	}
}

func TestPollSignalsLiveDaemon(t *testing.T) {
	mgr, st := pollTestManager(t)
	seedPIDFile(t, st, 424242)
	mgr.PIDAliveFunc = func(int) bool { return true }
	var calls [][2]int
	mgr.SignalFunc = recordingSignaler(&calls, nil)

	result, err := mgr.Poll()
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if result.Label != Label || result.PID != 424242 {
		t.Errorf("Poll result = %+v, want label %s pid 424242", result, Label)
	}
	want := [2]int{424242, int(syscall.SIGUSR1)}
	if len(calls) != 1 || calls[0] != want {
		t.Errorf("signal calls = %v, want one SIGUSR1 to 424242", calls)
	}
}

func TestPollNotRunningCasesSignalNothing(t *testing.T) {
	cases := []struct {
		name  string
		seed  func(t *testing.T, st *store.Store)
		alive bool
	}{
		{name: "no pidfile", seed: func(t *testing.T, st *store.Store) {}, alive: true},
		{name: "unparseable pidfile", seed: func(t *testing.T, st *store.Store) {
			if err := os.WriteFile(st.DaemonPIDPath(), []byte("not-a-pid\n"), 0o644); err != nil {
				t.Fatalf("seed pidfile: %v", err)
			}
		}, alive: true},
		{name: "stale pidfile", seed: func(t *testing.T, st *store.Store) { seedPIDFile(t, st, 424242) }, alive: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, st := pollTestManager(t)
			tc.seed(t, st)
			mgr.PIDAliveFunc = func(int) bool { return tc.alive }
			var calls [][2]int
			mgr.SignalFunc = recordingSignaler(&calls, nil)
			if _, err := mgr.Poll(); !errors.Is(err, ErrNotRunning) {
				t.Fatalf("Poll err = %v, want ErrNotRunning", err)
			}
			if len(calls) != 0 {
				t.Errorf("signal calls = %v, want none signalled", calls)
			}
		})
	}
}

func TestPollSignalErrors(t *testing.T) {
	// Died between liveness check and signal: ESRCH -> ErrNotRunning.
	mgr, st := pollTestManager(t)
	seedPIDFile(t, st, 424242)
	mgr.PIDAliveFunc = func(int) bool { return true }
	var calls [][2]int
	mgr.SignalFunc = recordingSignaler(&calls, syscall.ESRCH)
	if _, err := mgr.Poll(); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Poll ESRCH err = %v, want ErrNotRunning", err)
	}

	// Other failure (e.g. permission): plain error, not ErrNotRunning.
	mgr.SignalFunc = recordingSignaler(&calls, syscall.EPERM)
	if _, err := mgr.Poll(); err == nil || errors.Is(err, ErrNotRunning) {
		t.Errorf("Poll EPERM err = %v, want non-nil non-ErrNotRunning", err)
	}
}

// M2 (review): an unreadable pidfile (read error, present=false) is a
// plain error, not ErrNotRunning — `daemon install` cannot fix EACCES.
func TestPollUnreadablePIDFileIsPlainError(t *testing.T) {
	mgr, st := pollTestManager(t)
	if err := os.Mkdir(st.DaemonPIDPath(), 0o755); err != nil {
		t.Fatalf("mkdir pidfile path: %v", err)
	}
	var calls [][2]int
	mgr.SignalFunc = recordingSignaler(&calls, nil)
	_, err := mgr.Poll()
	if err == nil || errors.Is(err, ErrNotRunning) {
		t.Fatalf("Poll unreadable err = %v, want non-nil non-ErrNotRunning", err)
	}
	if len(calls) != 0 {
		t.Errorf("signal calls = %v, want none signalled", calls)
	}
}
