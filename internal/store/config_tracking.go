package store

import (
	"gopkg.in/yaml.v3"
)

// config.yaml / tracking.yaml convenience wrappers around the generic
// NodeFile mechanics. Both files are edited via YAML node trees, never by
// marshaling structs over them (SPEC section 4).

// LoadConfig loads config.yaml as a node tree.
func (s *Store) LoadConfig() (*NodeFile, error) {
	return s.LoadNode(s.ConfigPath())
}

// SaveConfig writes a mutated config document back (hash-guarded; see
// SaveNode).
func (s *Store) SaveConfig(f *NodeFile) error {
	return s.SaveNode(f)
}

// UpdateConfig applies mutate to the freshest config.yaml content and
// writes it back atomically under the lockfile (see UpdateNode).
func (s *Store) UpdateConfig(loaded *NodeFile, mutate func(doc *yaml.Node) error) error {
	return s.UpdateNode(loaded, mutate)
}

// MutateConfig is the one-shot form of UpdateConfig: load, apply, save.
func (s *Store) MutateConfig(mutate func(doc *yaml.Node) error) error {
	loaded, err := s.LoadConfig()
	if err != nil {
		return err
	}
	return s.UpdateConfig(loaded, mutate)
}

// LoadTracking loads tracking.yaml as a node tree.
func (s *Store) LoadTracking() (*NodeFile, error) {
	f, err := s.LoadNode(s.TrackingPath())
	if err == nil {
		f.completeTracking = true
	}
	return f, err
}

// SaveTracking writes a mutated tracking document back (hash-guarded; see
// SaveNode). Prefer UpdateTracking when the handle may be stale. SaveNode
// completes the document (CompleteTracking) under lock after the hash
// check, so every save leaves all entries carrying every registry key.
func (s *Store) SaveTracking(f *NodeFile) error {
	if f != nil {
		f.completeTracking = true
	}
	return s.SaveNode(f)
}

// UpdateTracking applies mutate to the freshest tracking.yaml content and
// writes it back atomically under the lockfile. If tracking.yaml changed on
// disk since loaded was read (owner hand-edit), mutate is re-applied to the
// fresh content; if that is impossible, UpdateTracking fails cleanly and
// changes nothing (SPEC section 4).
func (s *Store) UpdateTracking(loaded *NodeFile, mutate func(doc *yaml.Node) error) error {
	return s.UpdateNode(loaded, func(doc *yaml.Node) error {
		if err := mutate(doc); err != nil {
			return err
		}
		return CompleteTracking(doc)
	})
}

// MutateTracking is the one-shot form of UpdateTracking: load, apply, save.
func (s *Store) MutateTracking(mutate func(doc *yaml.Node) error) error {
	loaded, err := s.LoadTracking()
	if err != nil {
		return err
	}
	return s.UpdateTracking(loaded, mutate)
}
