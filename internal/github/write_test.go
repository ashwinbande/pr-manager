package github

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 11 write tests (SPEC sections 11-12): every write op's exact
// gh argv against the fake-gh stub (invocation log), body-file paths
// in argv with the body itself never present, and sanitised gh
// failures. No test touches real GitHub.

// writeResponsesDir writes canned stub responses (001.json, ...) with
// the given contents in invocation order.
func writeResponsesDir(t *testing.T, contents ...string) string {
	t.Helper()
	dir := t.TempDir()
	for i, content := range contents {
		path := filepath.Join(dir, fmt.Sprintf("%03d.json", i+1))
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write canned response %d: %v", i+1, err)
		}
	}
	return dir
}

func argvOf(invs []invocation) []string {
	out := make([]string, len(invs))
	for i, inv := range invs {
		out[i] = inv.argv
	}
	return out
}

func TestWriteOpenPRArgv(t *testing.T) {
	logPath := setupFakeGH(t, writeResponsesDir(t, "opened\n"))

	if err := NewClient().OpenPR(context.Background(), "delightiq/diq-backend", 7002); err != nil {
		t.Fatalf("OpenPR: %v", err)
	}
	invs := readInvocations(t, logPath)
	want := []string{"pr view 7002 --repo delightiq/diq-backend --web"}
	if got := argvOf(invs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("argv = %v, want %v", got, want)
	}
}

func TestWriteDiffPRArgvAndRawPatch(t *testing.T) {
	patch := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old\n+new\n"
	logPath := setupFakeGH(t, writeResponsesDir(t, patch))

	got, err := NewClient().DiffPR(context.Background(), "delightiq/diq-backend", 7002)
	if err != nil {
		t.Fatalf("DiffPR: %v", err)
	}
	if got != patch {
		t.Errorf("patch = %q, want raw stub output %q", got, patch)
	}
	invs := readInvocations(t, logPath)
	want := []string{"pr diff 7002 --repo delightiq/diq-backend"}
	if got := argvOf(invs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("argv = %v, want %v", got, want)
	}
}

func TestWriteRequestReviewersArgv(t *testing.T) {
	cases := []struct {
		name string
		user []string
		team []string
		want []string
	}{
		{
			name: "user only",
			user: []string{"alice", "bob"},
			want: []string{
				"api repos/delightiq/diq-backend/pulls/7002/requested_reviewers -X POST -f reviewers[]=alice -f reviewers[]=bob",
			},
		},
		{
			name: "team only",
			team: []string{"platform-team"},
			want: []string{
				"api repos/delightiq/diq-backend/pulls/7002/requested_reviewers -X POST -f team_reviewers[]=platform-team",
			},
		},
		{
			// SPEC section 11: one POST per reviewer kind,
			// users first then teams (documented choice in
			// github/write.go).
			name: "mixed users then teams",
			user: []string{"alice"},
			team: []string{"platform-team", "backend-reviewers"},
			want: []string{
				"api repos/delightiq/diq-backend/pulls/7002/requested_reviewers -X POST -f reviewers[]=alice",
				"api repos/delightiq/diq-backend/pulls/7002/requested_reviewers -X POST -f team_reviewers[]=platform-team -f team_reviewers[]=backend-reviewers",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses := make([]string, len(tc.want))
			for i := range responses {
				responses[i] = "{}\n"
			}
			logPath := setupFakeGH(t, writeResponsesDir(t, responses...))

			if err := NewClient().RequestReviewers(context.Background(), "delightiq/diq-backend", 7002, tc.user, tc.team); err != nil {
				t.Fatalf("RequestReviewers: %v", err)
			}
			invs := readInvocations(t, logPath)
			if got := argvOf(invs); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("argv = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWriteApproveCommentArgvAndBodyNeverInArgv(t *testing.T) {
	bodyPath := filepath.Join(t.TempDir(), "body.txt")
	const secretBody = "please look at the race condition in detail"
	if err := os.WriteFile(bodyPath, []byte(secretBody), 0o600); err != nil {
		t.Fatalf("write body file: %v", err)
	}
	logPath := setupFakeGH(t, writeResponsesDir(t, "{}\n", "{}\n", "{}\n", "{}\n"))
	c := NewClient()
	ctx := context.Background()

	if err := c.ApprovePR(ctx, "delightiq/diq-backend", 7002, ""); err != nil {
		t.Fatalf("ApprovePR no body: %v", err)
	}
	if err := c.ApprovePR(ctx, "delightiq/diq-backend", 7002, bodyPath); err != nil {
		t.Fatalf("ApprovePR with body file: %v", err)
	}
	if err := c.CommentPR(ctx, "delightiq/diq-backend", 7002, bodyPath); err != nil {
		t.Fatalf("CommentPR: %v", err)
	}

	invs := readInvocations(t, logPath)
	want := []string{
		"pr review 7002 --repo delightiq/diq-backend --approve",
		"pr review 7002 --repo delightiq/diq-backend --approve --body-file " + bodyPath,
		"pr review 7002 --repo delightiq/diq-backend --comment --body-file " + bodyPath,
	}
	if got := argvOf(invs); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("argv = %v, want %v", got, want)
	}
	for _, inv := range invs {
		if strings.Contains(inv.argv, secretBody) || strings.Contains(inv.argv, "race condition") {
			t.Errorf("body text leaked into argv: %q", inv.argv)
		}
	}
	// The github layer never deletes a caller-supplied body file;
	// deletion is core's job for files core created.
	if data, err := os.ReadFile(bodyPath); err != nil || string(data) != secretBody {
		t.Errorf("caller body file after calls = %q err=%v, want intact", data, err)
	}
}

func TestWriteMergeArgv(t *testing.T) {
	cases := []struct {
		method string
		delete bool
		want   string
	}{
		{"merge", false, "pr merge 7002 --repo delightiq/diq-backend --merge"},
		{"squash", true, "pr merge 7002 --repo delightiq/diq-backend --squash --delete-branch"},
		{"rebase", false, "pr merge 7002 --repo delightiq/diq-backend --rebase"},
		{"merge", true, "pr merge 7002 --repo delightiq/diq-backend --merge --delete-branch"},
	}
	for _, tc := range cases {
		t.Run(tc.method+"/"+fmt.Sprint(tc.delete), func(t *testing.T) {
			logPath := setupFakeGH(t, writeResponsesDir(t, "merged\n"))
			if err := NewClient().MergePR(context.Background(), "delightiq/diq-backend", 7002, tc.method, tc.delete); err != nil {
				t.Fatalf("MergePR: %v", err)
			}
			invs := readInvocations(t, logPath)
			if got := argvOf(invs); fmt.Sprint(got) != fmt.Sprint([]string{tc.want}) {
				t.Errorf("argv = %v, want [%q]", got, tc.want)
			}
		})
	}
}

func TestWriteGhFailureSurfacedSanitised(t *testing.T) {
	logPath := setupFakeGH(t, writeResponsesDir(t, "{}\n"))
	t.Setenv("FAKEGH_FAIL_ON", "1")

	err := NewClient().ApprovePR(context.Background(), "delightiq/diq-backend", 7002, "")
	if err == nil {
		t.Fatal("ApprovePR succeeded against failing stub, want error")
	}
	if !strings.Contains(err.Error(), "simulated gh failure") {
		t.Errorf("err = %q, want stub stderr surfaced", err)
	}
	if !strings.Contains(err.Error(), "gh pr review 7002") {
		t.Errorf("err = %q, want argv context", err)
	}
	if invs := readInvocations(t, logPath); len(invs) != 1 {
		t.Errorf("invocations = %d, want 1", len(invs))
	}
}

func TestSanitizeGHDetailDropsTokenMaterial(t *testing.T) {
	in := "graphql: something broke\n" +
		"Token scopes: 'repo', 'workflow'\n" +
		"Authorization: bearer gho_abc123secret\n" +
		"also failed with gho_abc123secret in a line\n"
	got := SanitizeGHDetail(in)
	if strings.Contains(got, "Token scopes") || strings.Contains(got, "gho_") || strings.Contains(got, "Authorization") {
		t.Errorf("sanitised = %q, want no token material", got)
	}
	if !strings.Contains(got, "something broke") {
		t.Errorf("sanitised = %q, want the real failure kept", got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("sanitised = %q, want single condensed line", got)
	}
}

func TestWriteInvalidInputsMakeNoGhCall(t *testing.T) {
	logPath := setupFakeGH(t, writeResponsesDir(t, "{}\n"))
	c := NewClient()
	ctx := context.Background()

	if err := c.OpenPR(ctx, "not-a-repo", 7002); err == nil {
		t.Error("OpenPR bad repo succeeded, want error")
	}
	if err := c.OpenPR(ctx, "delightiq/diq-backend", 0); err == nil {
		t.Error("OpenPR number 0 succeeded, want error")
	}
	if _, err := c.DiffPR(ctx, "delightiq/diq-backend", -1); err == nil {
		t.Error("DiffPR negative number succeeded, want error")
	}
	if err := c.RequestReviewers(ctx, "delightiq/diq-backend", 7002, nil, nil); err == nil {
		t.Error("RequestReviewers empty set succeeded, want error")
	}
	if err := c.CommentPR(ctx, "delightiq/diq-backend", 7002, ""); err == nil {
		t.Error("CommentPR empty body file succeeded, want error")
	}
	if err := c.MergePR(ctx, "delightiq/diq-backend", 7002, "fast-forward", false); err == nil {
		t.Error("MergePR bad method succeeded, want error")
	}
	if invs := readInvocations(t, logPath); len(invs) != 0 {
		t.Errorf("invocations = %d, want 0 for invalid inputs (%v)", len(invs), argvOf(invs))
	}
}
