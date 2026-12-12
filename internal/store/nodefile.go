package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// NodeFile is a YAML file loaded as a yaml.Node tree plus the identity of
// the bytes it was loaded from (content hash + mtime). Writes go through
// the lockfile + atomic write in this package, never by marshaling structs
// over the file, so owner comments and formatting survive (SPEC section 4).
type NodeFile struct {
	Path string

	doc     *yaml.Node
	hash    string // hex sha256 of the bytes last read/written; "" if the file did not exist
	modTime time.Time
	// completeTracking marks a tracking.yaml handle: SaveNode completes
	// the document (CompleteTracking) after lock+hash check, before
	// encode, so completion never mutates a stale caller's doc.
	completeTracking bool
}

// Doc returns the document node. Mutations should go through Store update
// methods (or be followed by a hash-guarded SaveNode call).
func (f *NodeFile) Doc() *yaml.Node { return f.doc }

// Hash returns the hex sha256 of the file contents this NodeFile was loaded
// from (or last wrote). It is "" for a not-yet-created file.
func (f *NodeFile) Hash() string { return f.hash }

// ModTime returns the file mtime when this NodeFile was loaded/last wrote.
func (f *NodeFile) ModTime() time.Time { return f.modTime }

// RootMapping returns the document's root mapping node.
func (f *NodeFile) RootMapping() (*yaml.Node, error) {
	root, err := DocumentRootMapping(f.doc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Path, err)
	}
	return root, nil
}

// NewNodeFile creates an in-memory document (a single empty mapping) for a
// path that does not exist yet. Saving it fails with ErrStaleFile if the
// file appears on disk in the meantime.
func NewNodeFile(path string) *NodeFile {
	return &NodeFile{
		Path: path,
		doc: &yaml.Node{
			Kind: yaml.DocumentNode,
			Content: []*yaml.Node{
				{Kind: yaml.MappingNode, Tag: "!!map"},
			},
		},
	}
}

// loadNodeFile reads path and parses it as a yaml.Node tree. A malformed
// file yields a *ParseError with file:line detail and modifies nothing.
func loadNodeFile(path string) (*NodeFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	doc, err := parseNodeBytes(path, data)
	if err != nil {
		return nil, err
	}
	f := &NodeFile{Path: path, doc: doc, hash: hashBytes(data)}
	if st, err := os.Stat(path); err == nil {
		f.modTime = st.ModTime()
	}
	return f, nil
}

func parseNodeBytes(path string, data []byte) (*yaml.Node, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return emptyDocument(), nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, &ParseError{Path: path, Err: err}
	}
	if doc.Kind == 0 || (doc.Kind == yaml.DocumentNode && len(doc.Content) == 0) {
		return emptyDocument(), nil
	}
	// A comment-only file decodes to a null root; normalise it to an empty
	// mapping so callers can add keys.
	if root := doc.Content[0]; root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return emptyDocument(), nil
	}
	return &doc, nil
}

func emptyDocument() *yaml.Node {
	return &yaml.Node{
		Kind: yaml.DocumentNode,
		Content: []*yaml.Node{
			{Kind: yaml.MappingNode, Tag: "!!map"},
		},
	}
}

// encodeNode re-encodes a node tree at indent 2. yaml.v3 preserves
// comments attached to keys/values byte-for-byte at this indent, but blank
// lines between entries and the indentation of comments inside trailing
// empty (null) blocks are normalised away — the node tree cannot represent
// them. See TestConfigEmptyHooksCommentsSurviveAsComments.
func encodeNode(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hashFileIfExists returns the content hash of path, with exists=false when
// the file is absent.
func hashFileIfExists(path string) (hash string, exists bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", path, err)
	}
	return hashBytes(data), true, nil
}

func (f *NodeFile) refreshAfterWrite(data []byte) {
	f.hash = hashBytes(data)
	if st, err := os.Stat(f.Path); err == nil {
		f.modTime = st.ModTime()
	}
}

// LoadNode loads the YAML node file at path.
func (s *Store) LoadNode(path string) (*NodeFile, error) {
	return loadNodeFile(path)
}

// SaveNode writes f's (already mutated) document tree back to its path,
// serialised through the lockfile and written atomically. If the file
// changed on disk since f was loaded, SaveNode fails with ErrStaleFile and
// changes nothing: use UpdateNode-family methods (UpdateTracking etc.) so
// the mutation can be re-applied to the fresh content instead.
func (s *Store) SaveNode(f *NodeFile) error {
	if f == nil {
		return errors.New("cannot save a nil NodeFile")
	}
	lock, err := s.acquireLock(f.Path)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	currentHash, _, err := hashFileIfExists(f.Path)
	if err != nil {
		return err
	}
	if currentHash != f.hash {
		return fmt.Errorf("%w: %s (reload and re-apply the mutation instead of overwriting)", ErrStaleFile, f.Path)
	}

	if f.completeTracking {
		if err := CompleteTracking(f.doc); err != nil {
			return err
		}
	}

	data, err := encodeNode(f.doc)
	if err != nil {
		return fmt.Errorf("%s: encode: %w", f.Path, err)
	}
	if err := writeFileAtomic(f.Path, data); err != nil {
		return err
	}
	f.refreshAfterWrite(data)
	return nil
}

// UpdateNode applies mutate to the freshest on-disk content of loaded.Path
// and writes the result back, all under the lockfile.
//
// The file is re-read under the lock and its hash compared with the one
// loaded recorded. If it changed on disk (owner hand-edit), mutate is
// applied to the fresh tree instead of the stale loaded one — the
// reload-and-reapply guard of SPEC section 4. If mutate fails on the fresh
// content (re-apply impossible), UpdateNode returns the error and changes
// nothing. On success loaded is refreshed to the written content so it can
// be reused for a further update.
//
// mutate receives the document node.
func (s *Store) UpdateNode(loaded *NodeFile, mutate func(doc *yaml.Node) error) error {
	if loaded == nil {
		return errors.New("cannot update a nil NodeFile")
	}
	if mutate == nil {
		return errors.New("cannot update with a nil mutation")
	}

	lock, err := s.acquireLock(loaded.Path)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	// Re-read under the lock. This is the fresh base for the mutation
	// whether or not the hash changed (identical hash => same content).
	fresh, err := loadNodeFile(loaded.Path)
	if err != nil {
		return err
	}
	changedOnDisk := fresh.hash != loaded.hash

	if err := mutate(fresh.doc); err != nil {
		if changedOnDisk {
			return fmt.Errorf("%s changed on disk and the mutation could not be re-applied; nothing was written: %w", loaded.Path, err)
		}
		return fmt.Errorf("%s: mutation not applied; nothing was written: %w", loaded.Path, err)
	}

	data, err := encodeNode(fresh.doc)
	if err != nil {
		return fmt.Errorf("%s: encode: %w", loaded.Path, err)
	}
	if err := writeFileAtomic(loaded.Path, data); err != nil {
		return err
	}

	// Refresh the caller's handle to the content now on disk.
	loaded.doc = fresh.doc
	loaded.refreshAfterWrite(data)
	return nil
}
