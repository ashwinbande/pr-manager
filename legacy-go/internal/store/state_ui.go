package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"gopkg.in/yaml.v3"
)

// state.yaml and ui.yaml are machine-only files and are struct-marshaled
// freely (SPEC section 4), still under their lockfiles and through atomic
// writes like every other YAML write.

// LoadState reads state.yaml. A missing file yields an empty version-1
// state (the daemon has simply never polled). A malformed file yields a
// *ParseError and modifies nothing.
func (s *Store) LoadState() (*State, error) {
	path := s.StatePath()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &State{StateVersion: 1, PRs: map[string]StatePR{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var st State
	if err := yaml.Unmarshal(data, &st); err != nil {
		return nil, &ParseError{Path: path, Err: err}
	}
	if err := checkVersion(path, "state_version", st.StateVersion); err != nil {
		return nil, err
	}
	if st.PRs == nil {
		st.PRs = map[string]StatePR{}
	}
	return &st, nil
}

// SaveState writes state.yaml atomically under its lockfile.
func (s *Store) SaveState(st *State) error {
	if st == nil {
		return errors.New("cannot save a nil State")
	}
	if st.StateVersion == 0 {
		st.StateVersion = 1
	}
	path := s.StatePath()
	lock, err := s.acquireLock(path)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	data, err := encodeStruct(st)
	if err != nil {
		return fmt.Errorf("%s: encode: %w", path, err)
	}
	return writeFileAtomic(path, data)
}

// LoadUI reads ui.yaml. A missing file yields an empty UI.
func (s *Store) LoadUI() (*UI, error) {
	path := s.UIPath()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &UI{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var ui UI
	if err := yaml.Unmarshal(data, &ui); err != nil {
		return nil, &ParseError{Path: path, Err: err}
	}
	return &ui, nil
}

// SaveUI writes ui.yaml atomically under its lockfile.
func (s *Store) SaveUI(ui *UI) error {
	if ui == nil {
		return errors.New("cannot save a nil UI")
	}
	path := s.UIPath()
	lock, err := s.acquireLock(path)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	data, err := encodeStruct(ui)
	if err != nil {
		return fmt.Errorf("%s: encode: %w", path, err)
	}
	return writeFileAtomic(path, data)
}

func encodeStruct(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
