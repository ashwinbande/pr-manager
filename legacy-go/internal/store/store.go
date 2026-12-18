// Package store implements SPEC section 4 file persistence for pr-manager:
// config.yaml / tracking.yaml via yaml.Node read-modify-write (comments and
// formatting preserved), state.yaml / ui.yaml via structs, atomic writes,
// O_EXCL PID lockfiles, and the tracking.yaml hash reload-and-reapply guard.
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultLockTimeout is how long acquiring a lockfile waits on a live holder
// before giving up with ErrLockTimeout (SPEC section 4).
const DefaultLockTimeout = 30 * time.Second

const defaultLockPollInterval = 25 * time.Millisecond

// unparseableLockGrace is how long an unreadable lockfile must exist before
// it may be broken. A lockfile is momentarily empty between its O_EXCL
// creation and the holder writing its PID, so breaking an unparseable lock
// instantly could break a live lock. A file that stays unparseable longer
// than this is treated as abandoned.
const unparseableLockGrace = 2 * time.Second

// ErrLockTimeout is returned when a lockfile is held by a live PID for the
// whole lock timeout.
var ErrLockTimeout = errors.New("timed out waiting for lock")

// ErrStaleFile is returned by direct saves when the file changed on disk
// since it was loaded. The caller must reload and re-apply its mutation
// (see UpdateTracking / UpdateConfig) instead of overwriting.
var ErrStaleFile = errors.New("file changed on disk since it was loaded")

// ErrUnsupportedVersion is returned when a schema version field is newer
// than this build understands (SPEC section 19).
var ErrUnsupportedVersion = errors.New("unsupported schema version")

// ParseError is a precise file:line-style parse failure. The underlying
// yaml error already carries the line number.
type ParseError struct {
	Path string
	Err  error
}

func (e *ParseError) Error() string { return fmt.Sprintf("%s: %v", e.Path, e.Err) }
func (e *ParseError) Unwrap() error { return e.Err }

// Store is rooted at one config directory (SPEC section 4).
type Store struct {
	Dir string

	// LockTimeout bounds how long lock acquisition waits on a live holder.
	// Zero means DefaultLockTimeout. A negative value means "do not wait".
	LockTimeout time.Duration

	// LockPollInterval is how often a waiter re-checks a held lock.
	// Zero (or negative) means a small default.
	LockPollInterval time.Duration

	// Now supplies timestamps written into lockfiles. Nil means time.Now.
	// It is not used for lock-wait timing (a fake clock would never expire).
	Now func() time.Time
}

// New resolves dir (explicit > $PR_MANAGER_CONFIG_DIR > ~/.config/pr-manager) and
// expands a leading "~".
func New(dir string) (*Store, error) {
	resolved, err := ResolveDir(dir)
	if err != nil {
		return nil, err
	}
	return &Store{Dir: resolved}, nil
}

// ResolveDir returns the config directory for an explicit override, which
// may be empty.
func ResolveDir(explicit string) (string, error) {
	if explicit != "" {
		return ExpandHome(explicit)
	}
	if fromEnv := os.Getenv("PR_MANAGER_CONFIG_DIR"); fromEnv != "" {
		return ExpandHome(fromEnv)
	}
	return DefaultDir()
}

// DefaultDir is ~/.config/pr-manager per SPEC section 4. Note this is not
// os.UserConfigDir(), which on macOS points at ~/Library/Application Support.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "pr-manager"), nil
}

// ExpandHome expands a leading "~" or "~/".
func ExpandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if path == "~" {
			return home, nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) lockTimeout() time.Duration {
	if s.LockTimeout != 0 {
		return s.LockTimeout
	}
	return DefaultLockTimeout
}

func (s *Store) lockPollInterval() time.Duration {
	if s.LockPollInterval > 0 {
		return s.LockPollInterval
	}
	return defaultLockPollInterval
}

// EnsureDir creates the config directory if needed.
func (s *Store) EnsureDir() error {
	return os.MkdirAll(s.Dir, 0o755)
}

// File paths inside the config dir (SPEC section 4 table).
func (s *Store) ConfigPath() string   { return filepath.Join(s.Dir, "config.yaml") }
func (s *Store) TrackingPath() string { return filepath.Join(s.Dir, "tracking.yaml") }
func (s *Store) StatePath() string    { return filepath.Join(s.Dir, "state.yaml") }
func (s *Store) UIPath() string       { return filepath.Join(s.Dir, "ui.yaml") }

// ActionsLogPath is the append-only hook action log (SPEC section 8.5).
// Its lockfile is ActionsLogPath()+".lock" via AcquireLock.
func (s *Store) ActionsLogPath() string { return filepath.Join(s.Dir, "actions.log") }

// DaemonPIDPath is the daemon single-instance pidfile (SPEC section 6).
func (s *Store) DaemonPIDPath() string { return filepath.Join(s.Dir, "daemon.pid") }

// DaemonLogPath is the daemon's stdout/stderr log under launchd
// (SPEC section 6). The daemon itself only rotates it at startup.
func (s *Store) DaemonLogPath() string { return filepath.Join(s.Dir, "daemon.log") }
