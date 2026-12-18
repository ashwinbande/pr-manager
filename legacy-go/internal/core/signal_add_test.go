package core

import (
	"fmt"
	"os"
	"syscall"
	"testing"
)

func TestSignalDaemonAfterAddCreateUntrack(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	signals := 0
	svc.Signal = func(pid int, sig syscall.Signal) error {
		signals++
		if sig != syscall.SIGUSR1 {
			t.Fatalf("signal = %v, want SIGUSR1", sig)
		}
		return nil
	}
	if err := os.WriteFile(s.DaemonPIDPath(), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, svc, "Alpha", backend7002)
	if signals != 1 {
		t.Fatalf("after CreateFeature with PR: signals=%d want 1", signals)
	}
	mustAdd(t, svc, "Alpha", backend7003)
	if signals != 2 {
		t.Fatalf("after AddPRs: signals=%d want 2", signals)
	}
	// Failed add (duplicate) must not signal.
	if _, err := svc.AddPRs("Alpha", []string{backend7003}); err == nil {
		t.Fatal("duplicate add succeeded")
	}
	if signals != 2 {
		t.Fatalf("after failed add: signals=%d want 2", signals)
	}
	if _, err := svc.UntrackPR(PRRef{Raw: backend7003}, true); err != nil {
		t.Fatalf("UntrackPR: %v", err)
	}
	if signals != 3 {
		t.Fatalf("after UntrackPR: signals=%d want 3", signals)
	}
}
