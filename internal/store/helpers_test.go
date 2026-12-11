package store

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// trackingSample is hand-written in the exact style the yaml.v3 encoder
// reproduces at indent 2 (indented sequences, no blank lines), so a node
// edit can be asserted byte-for-byte outside the edited node.
const trackingSample = `# tracking.yaml - hand-edited, keep my comments
tracking_version: 1 # schema version
features:
  # the big one
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002 # email/meeting APIs
        stack: 1
        self_reviewed_at: 2026-12-11T10:00:00Z # when I looked at it
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
`

const pr7002URL = "https://github.com/delightiq/diq-backend/pull/7002"
const pr7003URL = "https://github.com/delightiq/diq-backend/pull/7003"

// setSelfReviewedAt returns a mutation that sets self_reviewed_at on the PR
// with the given URL, preserving comments via MappingSet.
func setSelfReviewedAt(url string, ts time.Time) func(doc *yaml.Node) error {
	return func(doc *yaml.Node) error {
		pr, err := findPRMapping(doc, url)
		if err != nil {
			return err
		}
		MappingSet(pr, "self_reviewed_at", TimestampNode(ts))
		return nil
	}
}

func findPRMapping(doc *yaml.Node, url string) (*yaml.Node, error) {
	root, err := DocumentRootMapping(doc)
	if err != nil {
		return nil, err
	}
	features := MappingGet(root, "features")
	if features == nil || features.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("no features list")
	}
	for _, feature := range features.Content {
		prs := MappingGet(feature, "prs")
		if prs == nil {
			continue
		}
		for _, pr := range prs.Content {
			if v := MappingGet(pr, "url"); v != nil && v.Value == url {
				return pr, nil
			}
		}
	}
	return nil, fmt.Errorf("tracked PR %s not found", url)
}

func prSelfReviewedAt(t *testing.T, doc *yaml.Node, url string) string {
	t.Helper()
	pr, err := findPRMapping(doc, url)
	if err != nil {
		t.Fatalf("find PR %s: %v", url, err)
	}
	v := MappingGet(pr, "self_reviewed_at")
	if v == nil {
		t.Fatalf("PR %s has no self_reviewed_at", url)
	}
	return v.Value
}

// deadPID returns a PID that was alive a moment ago and is now dead.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill sleep %d: %v", pid, err)
	}
	_ = cmd.Wait()
	if pidAlive(pid) {
		t.Fatalf("pid %d still considered alive after kill+wait", pid)
	}
	return pid
}
