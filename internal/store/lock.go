package store

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// fileLock is one held lockfile. Release removes the file only if its token
// still matches, so a holder can never delete a successor's lock.
type fileLock struct {
	path     string
	token    string
	released bool
}

// acquireLock creates target+".lock" with O_EXCL and writes pid, timestamp
// and a random token into it (SPEC section 4).
//
// A lock held by a live PID is waited on (sleep-safe: its age is irrelevant)
// until the store's lock timeout, then ErrLockTimeout is returned. A lock is
// broken only when its recorded PID is dead (kill(pid, 0) -> ESRCH) or its
// contents are unparseable beyond the short creation grace period.
func (s *Store) acquireLock(target string) (*fileLock, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, fmt.Errorf("create lock dir for %s: %w", target, err)
	}
	lockPath := target + ".lock"
	timeout := s.lockTimeout()
	deadline := time.Now().Add(timeout)
	poll := s.lockPollInterval()
	token := randomToken()

	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			content := fmt.Sprintf("pid: %d\ntimestamp: %s\ntoken: %s\n",
				os.Getpid(), s.now().UTC().Format(time.RFC3339), token)
			if err := writeLockContent(f, content); err != nil {
				_ = os.Remove(lockPath)
				return nil, fmt.Errorf("write lock %s: %w", lockPath, err)
			}
			return &fileLock{path: lockPath, token: token}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("create lock %s: %w", lockPath, err)
		}

		holderPID, holderKnown, content, modTime, readErr := readLock(lockPath)
		switch {
		case errors.Is(readErr, fs.ErrNotExist):
			continue // holder just released; retry immediately
		case readErr == nil && holderKnown && !pidAlive(holderPID):
			// Dead holder: safe to break at any age.
			if breakLock(lockPath, content) {
				continue
			}
		case readErr == nil && !holderKnown && time.Since(modTime) >= unparseableLockGrace:
			// Unparseable and not just-created (creation race grace):
			// treat as abandoned.
			if breakLock(lockPath, content) {
				continue
			}
		}

		// Held by a live PID (or unparseable-but-fresh, or a breaker raced
		// us): wait until the deadline, then fail cleanly.
		now := time.Now()
		if !now.Before(deadline) {
			if holderKnown {
				return nil, fmt.Errorf("%w: %s held by pid %d after %s", ErrLockTimeout, lockPath, holderPID, timeout)
			}
			return nil, fmt.Errorf("%w: %s held by an unknown holder after %s", ErrLockTimeout, lockPath, timeout)
		}
		sleep := poll
		if remaining := deadline.Sub(now); remaining < sleep {
			sleep = remaining
		}
		if sleep > 0 {
			time.Sleep(sleep)
		}
	}
}

func writeLockContent(f *os.File, content string) error {
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// AcquireLock acquires target's lockfile (target+".lock", the SPEC
// section 4 pattern) and returns its release function. It holds exactly
// the semantics of the internal acquireLock: O_EXCL create with pid +
// timestamp + token, a live holder is waited on up to the store's lock
// timeout, a dead/unparseable holder's lock is broken. Exported for the
// actions.log append path (SPEC section 8.5), which needs the same
// lockfile protocol around a non-YAML file: daemon appends and
// `pr-manager hooks test --execute` appends must serialise — including
// across log rotation — so a manual test run can never race a daemon
// rotation mid-rename. The returned release function is idempotent.
func (s *Store) AcquireLock(target string) (func() error, error) {
	lock, err := s.acquireLock(target)
	if err != nil {
		return nil, err
	}
	return lock.Release, nil
}

// Release removes the lockfile if it still carries this lock's token.
// It is idempotent.
func (l *fileLock) Release() error {
	if l == nil || l.released {
		return nil
	}
	l.released = true

	data, err := os.ReadFile(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read lock %s for release: %w", l.path, err)
	}
	// Only remove our own lock. A missing/mismatched token means the file
	// was replaced (e.g. broken and re-acquired by someone else).
	if tok := parseLockField(data, "token"); tok == "" || tok != l.token {
		return nil
	}
	if err := os.Remove(l.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove lock %s: %w", l.path, err)
	}
	return nil
}

// PIDAlive reports whether pid refers to a live process (see pidAlive).
// Exported for the daemon pidfile single-instance check and
// `daemon status` (Task 10).
func PIDAlive(pid int) bool { return pidAlive(pid) }

// pidAlive reports whether pid refers to a live process: kill(pid, 0)
// succeeding, or failing with EPERM (alive, owned by someone else), means
// alive; ESRCH means dead.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	if errors.Is(err, syscall.EPERM) {
		return true
	}
	return false
}

func readLock(lockPath string) (pid int, known bool, content []byte, modTime time.Time, err error) {
	st, err := os.Stat(lockPath)
	if err != nil {
		return 0, false, nil, time.Time{}, err
	}
	modTime = st.ModTime()
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return 0, false, nil, modTime, err
	}
	pid, known = parseLockPID(data)
	return pid, known, data, modTime, nil
}

// breakLock removes the lockfile only if its contents are byte-identical to
// what the breaker observed, narrowing the window in which a breaker could
// delete a successor's fresh lock. (A lockfile protocol cannot fully close
// that race; the identity re-check is the standard mitigation.)
func breakLock(lockPath string, expected []byte) bool {
	current, err := os.ReadFile(lockPath)
	if err != nil || !bytes.Equal(current, expected) {
		return false
	}
	return os.Remove(lockPath) == nil
}

// parseLockPID extracts the holder PID from lockfile contents written by
// acquireLock ("pid: N") or hand-written in tests ("N ..."). The second
// return value is false when no PID can be parsed.
func parseLockPID(data []byte) (int, bool) {
	if v := parseLockField(data, "pid"); v != "" {
		if pid, err := strconv.Atoi(v); err == nil && pid > 0 {
			return pid, true
		}
		return 0, false
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, false
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func parseLockField(data []byte, field string) string {
	prefix := field + ":"
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func randomToken() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
