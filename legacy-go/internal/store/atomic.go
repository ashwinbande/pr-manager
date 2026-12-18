package store

import (
	"fmt"
	"os"
	"path/filepath"
)

// writeFileAtomic writes data to a temp file in the same directory, fsyncs
// it, then renames it over path (SPEC section 4). The temp file is removed
// on any failure; an existing target keeps its permission bits.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir for %s: %w", path, err)
	}

	perm := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		perm = st.Mode().Perm()
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpName, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync temp file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s over %s: %w", tmpName, path, err)
	}
	renamed = true

	// Best effort: persist the rename itself. Some filesystems do not
	// support directory fsync; the rename has already happened either way.
	_ = syncDir(dir)
	return nil
}

// WriteFileAtomic writes raw bytes to path atomically (temp file in the
// same directory, fsync, rename) without taking path's lockfile. It is
// for files whose writer provides its own serialisation — the daemon
// pidfile (serialised by a short lockfile hold around the
// check-and-write, Task 10) and the launchd plist (single installer).
func WriteFileAtomic(path string, data []byte) error {
	return writeFileAtomic(path, data)
}

// WriteAtomic writes raw bytes to path under path's lockfile, atomically
// (temp file in the same directory, fsync, rename). It is for files whose
// content is generated as text rather than edited as a node tree — today
// that is the starter config.yaml written by `pr-manager config init`; once
// written, config.yaml is only ever edited through node trees.
func (s *Store) WriteAtomic(path string, data []byte) error {
	lock, err := s.acquireLock(path)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	return writeFileAtomic(path, data)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Sync()
}
