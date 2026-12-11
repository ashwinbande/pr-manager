package github

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fake-`gh` harness helpers (SPEC section 16). Tests put
// testdata/fakegh first on PATH, so `gh` resolves to the stub; no test
// touches real GitHub. See testdata/fakegh/README.md for the protocol.

func fakeGHDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fakegh"))
	if err != nil {
		t.Fatalf("resolve fakegh dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gh")); err != nil {
		t.Fatalf("fake gh stub not found at %s: %v", dir, err)
	}
	return dir
}

// setupFakeGH puts the stub first on PATH serving canned responses from
// responsesDir and returns the invocation-log path.
func setupFakeGH(t *testing.T, responsesDir string) string {
	t.Helper()
	dir := fakeGHDir(t)
	logPath := filepath.Join(t.TempDir(), "invocations.log")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEGH_LOG", logPath)
	t.Setenv("FAKEGH_RESPONSES", responsesDir)
	t.Setenv("FAKEGH_STATE", logPath+".seq")
	return logPath
}

func setupScenario(t *testing.T, name string) string {
	t.Helper()
	return setupFakeGH(t, filepath.Join(fakeGHDir(t), "scenarios", name))
}

type invocation struct {
	argv  string // args after the program name, space-joined (stub format)
	stdin string
}

// readInvocations parses the stub log written by testdata/fakegh/gh.
func readInvocations(t *testing.T, logPath string) []invocation {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read invocation log: %v", err)
	}
	var out []invocation
	for _, block := range strings.Split(string(data), "=== invocation ===\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		block = strings.TrimSuffix(block, "=== end invocation ===")
		var inv invocation
		lines := strings.SplitN(block, "\n", 3)
		if len(lines) < 3 || !strings.HasPrefix(lines[0], "argv:") || lines[1] != "stdin:" {
			t.Fatalf("malformed invocation log block:\n%s", block)
		}
		inv.argv = strings.TrimSpace(strings.TrimPrefix(lines[0], "argv:"))
		inv.stdin = lines[2]
		out = append(out, inv)
	}
	return out
}

// stdinPayload decodes an invocation's stdin as the GraphQL request JSON
// the client sends via `gh api graphql --input -`.
func stdinPayload(t *testing.T, inv invocation) (query string, variables map[string]any) {
	t.Helper()
	var payload struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal([]byte(inv.stdin), &payload); err != nil {
		t.Fatalf("invocation stdin is not GraphQL request JSON: %v\n%s", err, inv.stdin)
	}
	return payload.Query, payload.Variables
}

// writeChunkScenario generates a scenario directory (in a temp dir) whose
// 001.json/002.json answer the two chunks of a 150-PR fetch. Generating
// the fixture here keeps 100-PR canned files out of the repo.
func writeChunkScenario(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	chunks := [][]int{rangeInts(1, 100), rangeInts(101, 150)}
	for i, chunk := range chunks {
		repo := map[string]any{}
		for _, n := range chunk {
			repo[fmt.Sprintf("p%d", n)] = chunkPR(n)
		}
		payload := map[string]any{
			"data": map[string]any{"repository": repo},
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal chunk fixture: %v", err)
		}
		path := filepath.Join(dir, fmt.Sprintf("%03d.json", i+1))
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write chunk fixture: %v", err)
		}
	}
	return dir
}

func rangeInts(lo, hi int) []int {
	out := make([]int, 0, hi-lo+1)
	for n := lo; n <= hi; n++ {
		out = append(out, n)
	}
	return out
}

func chunkPR(n int) map[string]any {
	emptyConn := func() map[string]any {
		return map[string]any{
			"nodes":    []any{},
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
		}
	}
	return map[string]any{
		"number":         n,
		"title":          fmt.Sprintf("chunked PR %d", n),
		"url":            fmt.Sprintf("https://github.com/delightiq/diq-backend/pull/%d", n),
		"state":          "OPEN",
		"isDraft":        false,
		"mergeable":      "MERGEABLE",
		"reviewDecision": nil,
		"headRefOid":     fmt.Sprintf("head%d", n),
		"baseRefOid":     fmt.Sprintf("base%d", n),
		"baseRefName":    "main",
		"headRefName":    fmt.Sprintf("feat/chunk-%d", n),
		"updatedAt":      "2026-12-11T10:00:00Z",
		"additions":      1,
		"deletions":      0,
		"changedFiles":   1,
		"commits": map[string]any{
			"nodes": []any{
				map[string]any{
					"commit": map[string]any{
						"statusCheckRollup": map[string]any{
							"contexts": emptyConn(),
						},
					},
				},
			},
		},
		"latestReviews":  emptyConn(),
		"reviewRequests": emptyConn(),
		"reviewThreads":  emptyConn(),
	}
}
