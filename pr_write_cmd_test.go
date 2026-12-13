package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 11 CLI write tests (SPEC sections 10.2, 10.5, 11, 12): the
// real core+github client stack against the fake-gh stub. Exact argv
// is asserted from the stub invocation log; blocked merges prove
// `gh pr merge` never reaches the stub (the write-log contains only
// the live-preflight GraphQL read). No test touches real GitHub and
// no test opens a browser: the stub eats `pr view --web`.

func setupWriteStub(t *testing.T, responses ...string) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "fakegh"))
	if err != nil {
		t.Fatalf("resolve fakegh dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gh")); err != nil {
		t.Fatalf("fake gh stub not found at %s: %v", dir, err)
	}
	respDir := t.TempDir()
	for i, content := range responses {
		path := filepath.Join(respDir, fmt.Sprintf("%03d.json", i+1))
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write canned response %d: %v", i+1, err)
		}
	}
	logPath := filepath.Join(t.TempDir(), "invocations.log")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEGH_LOG", logPath)
	t.Setenv("FAKEGH_RESPONSES", respDir)
	t.Setenv("FAKEGH_STATE", logPath+".seq")
	return logPath
}

// readStubArgvs returns each stub invocation's argv (space-joined).
func readStubArgvs(t *testing.T, logPath string) []string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read stub log: %v", err)
	}
	var out []string
	for _, block := range strings.Split(string(data), "=== invocation ===\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		block = strings.TrimSuffix(block, "=== end invocation ===")
		lines := strings.SplitN(block, "\n", 3)
		if len(lines) < 3 || !strings.HasPrefix(lines[0], "argv:") {
			t.Fatalf("malformed stub log block:\n%s", block)
		}
		out = append(out, strings.TrimSpace(strings.TrimPrefix(lines[0], "argv:")))
	}
	return out
}

func assertNoMergeArgv(t *testing.T, argvs []string) {
	t.Helper()
	for _, argv := range argvs {
		if strings.HasPrefix(argv, "pr merge ") {
			t.Fatalf("stub write-log contains a merge invocation %q (argvs=%v); blocked merges must never call gh pr merge", argv, argvs)
		}
	}
}

const writeCLIConfig = "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n"

const writeCLITracking = `tracking_version: 1
features:
  - name: F
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
`

func writeWriteFixture(t *testing.T, dir, configYAML, stateYAML string) {
	t.Helper()
	if configYAML == "" {
		configYAML = writeCLIConfig
	}
	files := map[string]string{
		"config.yaml":   configYAML,
		"tracking.yaml": writeCLITracking,
	}
	if stateYAML != "" {
		files["state.yaml"] = stateYAML
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
	}
}

const writeCLIState7002Diff = `state_version: 1
generated_at: 2026-12-11T11:59:00Z
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      title: "cli diff pr"
      url: "https://github.com/delightiq/diq-backend/pull/7002"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: ""
      additions: 11
      deletions: 2
      changedFiles: 3
      checks: []
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
`

const writeCLIState7002Team = `state_version: 1
generated_at: 2026-12-11T11:59:00Z
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      title: "cli team pr"
      url: "https://github.com/delightiq/diq-backend/pull/7002"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: ""
      additions: 1
      deletions: 0
      changedFiles: 1
      checks: []
      latestReviews:
        - authorLogin: alice
          state: CHANGES_REQUESTED
      reviewRequests:
        - kind: Team
          slug: platform-team
      unresolvedThreadCount: 0
    unresolved_epoch: 0
`

// livePRPayloadJSON builds one canned GraphQL response for the merge
// preflight fetch of PR number, with the given check nodes etc.
func livePRPayloadJSON(t *testing.T, number int, checkNodes []map[string]any, mergeable string, unresolved int) string {
	t.Helper()
	if mergeable == "" {
		mergeable = "MERGEABLE"
	}
	var threadNodes []any
	for i := 0; i < unresolved; i++ {
		threadNodes = append(threadNodes, map[string]any{"isResolved": false})
	}
	if threadNodes == nil {
		threadNodes = []any{}
	}
	var checks []any
	for _, c := range checkNodes {
		checks = append(checks, c)
	}
	if checks == nil {
		checks = []any{}
	}
	emptyConn := map[string]any{
		"nodes":    []any{},
		"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
	}
	pr := map[string]any{
		"number":         number,
		"title":          "live pr",
		"url":            fmt.Sprintf("https://github.com/delightiq/diq-backend/pull/%d", number),
		"author":         map[string]any{"login": "owner1"},
		"state":          "OPEN",
		"isDraft":        false,
		"mergeable":      mergeable,
		"reviewDecision": "APPROVED",
		"headRefOid":     "head1",
		"baseRefOid":     "base1",
		"baseRefName":    "main",
		"headRefName":    "feat/x",
		"updatedAt":      "2026-12-11T10:00:00Z",
		"additions":      10,
		"deletions":      2,
		"changedFiles":   3,
		"commits": map[string]any{
			"nodes": []any{
				map[string]any{
					"commit": map[string]any{
						"statusCheckRollup": map[string]any{
							"contexts": map[string]any{
								"nodes":    checks,
								"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
							},
						},
					},
				},
			},
		},
		"latestReviews":  emptyConn,
		"reviewRequests": emptyConn,
		"reviewThreads": map[string]any{
			"nodes":    threadNodes,
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
		},
	}
	payload := map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				fmt.Sprintf("p%d", number): pr,
			},
		},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal live payload: %v", err)
	}
	return string(data)
}

func greenNode() map[string]any {
	return map[string]any{
		"__typename": "CheckRun", "name": "ci", "status": "COMPLETED",
		"conclusion": "SUCCESS", "completedAt": "2026-12-11T09:58:00Z",
	}
}

func failedNode() map[string]any {
	return map[string]any{
		"__typename": "CheckRun", "name": "test", "status": "COMPLETED",
		"conclusion": "FAILURE", "completedAt": "2026-12-11T09:58:00Z",
	}
}

func TestCLIPrOpenArgv(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")
	logPath := setupWriteStub(t, "\n")

	stdout, _ := mustRun(t, dir, "pr", "open", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, "Opened https://github.com/delightiq/diq-backend/pull/7002") {
		t.Fatalf("stdout = %q, want Opened line", stdout)
	}
	argvs := readStubArgvs(t, logPath)
	want := []string{"pr view 7002 --repo delightiq/diq-backend --web"}
	if fmt.Sprint(argvs) != fmt.Sprint(want) {
		t.Errorf("argv = %v, want %v (stub eats --web; no browser in tests)", argvs, want)
	}
}

func TestCLIPrDiffTextRawAndJSONCounts(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", writeCLIState7002Diff)
	const patch = "diff --git a/x b/x\n-old\n+new\n"
	logPath := setupWriteStub(t, patch, patch)

	// Text mode: raw patch, byte-for-byte, nothing else.
	stdout, stderr := mustRun(t, dir, "pr", "diff", "delightiq/diq-backend#7002")
	if stdout != patch {
		t.Fatalf("diff text = %q, want raw patch %q (stderr=%q)", stdout, patch, stderr)
	}

	// JSON mode: {patch, additions, deletions, files} from snapshot counts.
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "diff", "delightiq/diq-backend#7002")...)
	if code != 0 {
		t.Fatalf("diff --json exit=%d stderr=%q", code, stderr)
	}
	data := dataMap(t, decodeJSONEnvelope(t, stdout))
	if data["patch"] != patch || data["additions"] != float64(11) || data["deletions"] != float64(2) || data["files"] != float64(3) {
		t.Fatalf("diff json data = %v, want patch + 11/2/3", data)
	}

	argvs := readStubArgvs(t, logPath)
	want := []string{
		"pr diff 7002 --repo delightiq/diq-backend",
		"pr diff 7002 --repo delightiq/diq-backend",
	}
	if fmt.Sprint(argvs) != fmt.Sprint(want) {
		t.Errorf("argv = %v, want %v", argvs, want)
	}
}

func TestCLIPrApproveBodyTempFile(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")
	logPath := setupWriteStub(t, "{}\n")
	const secret = "secret approval rationale body"

	stdout, _ := mustRun(t, dir, "pr", "approve", "delightiq/diq-backend#7002", "--body", secret)
	if !strings.Contains(stdout, "Approved https://github.com/delightiq/diq-backend/pull/7002") {
		t.Fatalf("stdout = %q, want Approved line", stdout)
	}
	argvs := readStubArgvs(t, logPath)
	if len(argvs) != 1 {
		t.Fatalf("argvs = %v, want exactly the approve call", argvs)
	}
	argv := argvs[0]
	prefix := "pr review 7002 --repo delightiq/diq-backend --approve --body-file "
	if !strings.HasPrefix(argv, prefix) {
		t.Fatalf("argv = %q, want prefix %q", argv, prefix)
	}
	if strings.Contains(argv, secret) || strings.Contains(argv, "rationale") {
		t.Errorf("body leaked into argv: %q", argv)
	}
	tmpPath := strings.TrimPrefix(argv, prefix)
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Errorf("temp body file %q still exists after approve (err=%v)", tmpPath, err)
	}
}

func TestCLIPrCommentMissingAndGivenBody(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")

	// Missing body: exit 2, stub never invoked.
	logPath := setupWriteStub(t, "{}\n")
	code, _, stderr := runCapture(argsFor(dir, "pr", "comment", "delightiq/diq-backend#7002")...)
	if code != 2 {
		t.Fatalf("comment without body exit=%d, want 2 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stderr, "requires a body") {
		t.Errorf("stderr = %q, want missing-body message", stderr)
	}
	if argvs := readStubArgvs(t, logPath); len(argvs) != 0 {
		t.Fatalf("argvs = %v, want no gh call without a body", argvs)
	}

	// --body-file passthrough: exact argv, user file intact.
	bodyFile := filepath.Join(dir, "comment.md")
	if err := os.WriteFile(bodyFile, []byte("please fix the flaky test"), 0o644); err != nil {
		t.Fatalf("write body file: %v", err)
	}
	logPath2 := setupWriteStub(t, "{}\n")
	mustRun(t, dir, "pr", "comment", "delightiq/diq-backend#7002", "--body-file", bodyFile)
	argvs := readStubArgvs(t, logPath2)
	want := []string{"pr review 7002 --repo delightiq/diq-backend --comment --body-file " + bodyFile}
	if fmt.Sprint(argvs) != fmt.Sprint(want) {
		t.Errorf("argv = %v, want %v", argvs, want)
	}
	if data, err := os.ReadFile(bodyFile); err != nil || !strings.Contains(string(data), "flaky") {
		t.Errorf("user body file after comment = %q err=%v, want intact", data, err)
	}
}

func TestCLIPrCommentsAndReply(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")
	const listResp = `{"data":{"repository":{"pullRequest":{"comments":{"nodes":[{"id":"IC1","author":{"login":"alice"},"body":"hello cli","createdAt":"2026-12-11T08:00:00Z","updatedAt":"2026-12-11T08:00:00Z","url":"https://example/1"}],"pageInfo":{"hasNextPage":false,"endCursor":null}},"reviews":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}},"reviewThreads":{"nodes":[{"id":"RT9","isResolved":false,"path":"a.go","line":3,"comments":{"nodes":[{"id":"TC1","author":{"login":"bob"},"body":"root note","createdAt":"2026-12-11T09:00:00Z","url":"https://example/2"}]}}],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}` + "\n"
	setupWriteStub(t, listResp)
	stdout, _ := mustRun(t, dir, "pr", "comments", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, "hello cli") || !strings.Contains(stdout, "[thread RT9 unresolved]") || !strings.Contains(stdout, "root note") {
		t.Fatalf("stdout = %q, want timeline lines", stdout)
	}

	// Reply without --thread: exit 2, no gh call.
	logPath := setupWriteStub(t, "{}\n")
	code, _, _ := runCapture(argsFor(dir, "pr", "reply", "delightiq/diq-backend#7002", "--body", "hi")...)
	if code != 2 {
		t.Fatalf("reply without thread exit=%d, want 2", code)
	}
	if argvs := readStubArgvs(t, logPath); len(argvs) != 0 {
		t.Fatalf("argvs = %v, want no gh call", argvs)
	}

	logPath2 := setupWriteStub(t, `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"TC9"}}}}`+"\n")
	stdout, _ = mustRun(t, dir, "pr", "reply", "delightiq/diq-backend#7002", "--thread", "RT9", "--body", "cli reply body")
	if !strings.Contains(stdout, "Replied in thread RT9") {
		t.Fatalf("stdout = %q, want reply confirmation", stdout)
	}
	if argvs := readStubArgvs(t, logPath2); len(argvs) != 1 || !strings.HasPrefix(argvs[0], "api graphql") {
		t.Fatalf("argvs = %v, want one graphql mutation call", argvs)
	}
}

func TestCLIPrReRequestTeamArgv(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", writeCLIState7002Team)
	logPath := setupWriteStub(t, "{}\n")

	stdout, _ := mustRun(t, dir, "pr", "re-request", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, "Re-requested review") || !strings.Contains(stdout, "platform-team") {
		t.Fatalf("stdout = %q, want re-requested from platform-team", stdout)
	}
	argvs := readStubArgvs(t, logPath)
	want := []string{
		"api repos/delightiq/diq-backend/pulls/7002/requested_reviewers -X POST -f team_reviewers[]=platform-team",
	}
	if fmt.Sprint(argvs) != fmt.Sprint(want) {
		t.Errorf("argv = %v, want %v (team slug must ride team_reviewers[])", argvs, want)
	}
}

func TestCLIPrMergeBlockedCINotGreenStubLog(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")
	logPath := setupWriteStub(t, livePRPayloadJSON(t, 7002, []map[string]any{failedNode()}, "MERGEABLE", 0))

	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "merge", "delightiq/diq-backend#7002", "--yes")...)
	if code != 4 {
		t.Fatalf("blocked merge exit=%d, want 4 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("blocked merge stdout = %q, want empty (error envelope on stderr)", stdout)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.OK || env.Error.Code != "ci_not_green" {
		t.Fatalf("error envelope = %+v, want ci_not_green", env.Error)
	}
	argvs := readStubArgvs(t, logPath)
	if len(argvs) != 1 || !strings.HasPrefix(argvs[0], "api graphql") {
		t.Fatalf("argvs = %v, want only the live preflight GraphQL read", argvs)
	}
	assertNoMergeArgv(t, argvs)
}

func TestCLIPrMergeAlreadyMergedBlocked(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")
	payload := livePRPayloadJSON(t, 7002, []map[string]any{greenNode()}, "MERGEABLE", 0)
	payload = strings.Replace(payload, `"state":"OPEN"`, `"state":"MERGED"`, 1)
	if !strings.Contains(payload, `"state":"MERGED"`) {
		t.Fatalf("payload missing MERGED state: %s", payload)
	}
	logPath := setupWriteStub(t, payload)

	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "merge", "delightiq/diq-backend#7002", "--yes")...)
	if code != 4 {
		t.Fatalf("merged merge exit=%d, want 4 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("merged merge stdout = %q, want empty (error envelope on stderr)", stdout)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.OK || env.Error.Code != "already_merged" {
		t.Fatalf("error envelope = %+v, want already_merged", env.Error)
	}
	assertNoMergeArgv(t, readStubArgvs(t, logPath))
}

func TestCLIPrMergeMissingYesConfirmationRequired(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")
	logPath := setupWriteStub(t, livePRPayloadJSON(t, 7002, []map[string]any{greenNode()}, "MERGEABLE", 0))

	// Non-TTY (runCapture buffers are not terminals) without --yes.
	code, _, stderr := runCapture(argsFor(dir, "--json", "pr", "merge", "delightiq/diq-backend#7002")...)
	if code != 4 {
		t.Fatalf("unconfirmed merge exit=%d, want 4 (stderr=%q)", code, stderr)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.OK || env.Error.Code != "confirmation_required" {
		t.Fatalf("error envelope = %+v, want confirmation_required", env.Error)
	}
	argvs := readStubArgvs(t, logPath)
	if len(argvs) != 1 {
		t.Fatalf("argvs = %v, want only the preflight read", argvs)
	}
	assertNoMergeArgv(t, argvs)
}

func TestCLIPrMergeSuccessArgvAndJSON(t *testing.T) {
	dir := t.TempDir()
	writeWriteFixture(t, dir, "", "")
	logPath := setupWriteStub(t,
		livePRPayloadJSON(t, 7002, []map[string]any{greenNode()}, "MERGEABLE", 0),
		"Merged pull request #7002\n",
	)

	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "merge", "delightiq/diq-backend#7002", "--yes", "--method", "squash", "--delete-branch")...)
	if code != 0 {
		t.Fatalf("merge exit=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	data := dataMap(t, decodeJSONEnvelope(t, stdout))
	if data["method"] != "squash" || data["delete_branch"] != true {
		t.Fatalf("merge data = %v, want method squash delete_branch true", data)
	}
	argvs := readStubArgvs(t, logPath)
	if len(argvs) != 2 {
		t.Fatalf("argvs = %v, want preflight read + merge", argvs)
	}
	if !strings.HasPrefix(argvs[0], "api graphql") {
		t.Errorf("first argv = %q, want the live preflight GraphQL read (never trust state.yaml)", argvs[0])
	}
	wantMerge := "pr merge 7002 --repo delightiq/diq-backend --squash --delete-branch"
	if argvs[1] != wantMerge {
		t.Errorf("merge argv = %q, want %q", argvs[1], wantMerge)
	}
}
