package github

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func mustFetch(t *testing.T, c *Client, repo string, numbers []int) []PR {
	t.Helper()
	prs, err := c.FetchRepoPRs(context.Background(), repo, numbers)
	if err != nil {
		t.Fatalf("FetchRepoPRs(%q, %v): %v", repo, numbers, err)
	}
	return prs
}

func parseTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return ts
}

func TestFetchBasicScenario(t *testing.T) {
	logPath := setupScenario(t, "basic")

	prs := mustFetch(t, NewClient(), "delightiq/diq-backend", []int{7002})
	if len(prs) != 1 {
		t.Fatalf("got %d PRs, want 1", len(prs))
	}
	pr := prs[0]
	if pr.Number != 7002 || pr.Title != "email/meeting APIs v2" || pr.State != "OPEN" ||
		pr.IsDraft || pr.Mergeable != "MERGEABLE" || pr.ReviewDecision != "APPROVED" {
		t.Errorf("scalar mismatch: %+v", pr)
	}
	if pr.AuthorLogin != "owner1" {
		t.Errorf("authorLogin = %q, want owner1 (Task 11 re-request author exclusion)", pr.AuthorLogin)
	}
	if pr.HeadRefOid != "head7002aaaa" || pr.BaseRefOid != "base7002bbbb" ||
		pr.BaseRefName != "main" || pr.HeadRefName != "feat/email-v2" {
		t.Errorf("ref mismatch: head=%q base=%q baseName=%q headName=%q",
			pr.HeadRefOid, pr.BaseRefOid, pr.BaseRefName, pr.HeadRefName)
	}
	if pr.Additions != 120 || pr.Deletions != 30 || pr.ChangedFiles != 4 {
		t.Errorf("diff stats mismatch: +%d -%d files=%d", pr.Additions, pr.Deletions, pr.ChangedFiles)
	}
	if !pr.UpdatedAt.Equal(parseTime(t, "2026-12-11T10:00:00Z")) {
		t.Errorf("updatedAt = %v", pr.UpdatedAt)
	}
	if !pr.CreatedAt.Equal(parseTime(t, "2026-12-10T10:00:00Z")) {
		t.Errorf("createdAt = %v", pr.CreatedAt)
	}

	if len(pr.Checks) != 2 {
		t.Fatalf("checks = %d, want 2: %+v", len(pr.Checks), pr.Checks)
	}
	c0 := pr.Checks[0]
	if c0.Kind != "CheckRun" || c0.Name != "ci / test" || c0.Status != "COMPLETED" ||
		c0.Conclusion != "SUCCESS" || !c0.CompletedAt.Equal(parseTime(t, "2026-12-11T09:58:00Z")) ||
		!c0.StartedAt.Equal(parseTime(t, "2026-12-11T09:50:00Z")) {
		t.Errorf("check[0] = %+v", c0)
	}
	if pr.Checks[1].Conclusion != "SKIPPED" ||
		!pr.Checks[1].StartedAt.Equal(parseTime(t, "2026-12-11T09:52:00Z")) {
		t.Errorf("check[1] = %+v", pr.Checks[1])
	}

	if len(pr.LatestReviews) != 1 || pr.LatestReviews[0].AuthorLogin != "alice" ||
		pr.LatestReviews[0].AuthorKind != "User" ||
		pr.LatestReviews[0].State != "APPROVED" || pr.LatestReviews[0].CommitOid != "head7002aaaa" ||
		!pr.LatestReviews[0].SubmittedAt.Equal(parseTime(t, "2026-12-11T09:00:00Z")) {
		t.Errorf("reviews = %+v", pr.LatestReviews)
	}

	// Reviewer union preserved distinctly: user login vs team slug.
	if len(pr.ReviewRequests) != 2 {
		t.Fatalf("reviewRequests = %+v, want 2", pr.ReviewRequests)
	}
	if r := pr.ReviewRequests[0]; r.Kind != "User" || r.Login != "bob" || r.Slug != "" || r.IsTeam() {
		t.Errorf("request[0] = %+v", r)
	}
	if r := pr.ReviewRequests[1]; r.Kind != "Team" || r.Slug != "platform-team" || r.Login != "" || !r.IsTeam() {
		t.Errorf("request[1] = %+v", r)
	}

	if pr.UnresolvedThreadCount != 1 {
		t.Errorf("unresolved threads = %d, want 1", pr.UnresolvedThreadCount)
	}

	// Exactly one gh invocation, with the SPEC section 5 query shape.
	invs := readInvocations(t, logPath)
	if len(invs) != 1 {
		t.Fatalf("invocations = %d, want 1", len(invs))
	}
	if invs[0].argv != "api graphql --input -" {
		t.Errorf("argv = %q, want %q", invs[0].argv, "api graphql --input -")
	}
	query, vars := stdinPayload(t, invs[0])
	for _, frag := range []string{
		"p7002: pullRequest(number: 7002)",
		"author { login }",
		"baseRefOid", "headRefOid", "reviewDecision",
		"commits(last: 1)", "statusCheckRollup", "contexts(first: 100)",
		"... on CheckRun { name status conclusion completedAt startedAt }",
		"... on StatusContext { context state createdAt }",
		"latestReviews(first: 100)",
		"author { __typename login }",
		"commitOid: commit { oid }",
		"... on User { login }", "... on Team { slug }",
		"reviewThreads(first: 100)", "isResolved",
		"pageInfo { hasNextPage endCursor }",
	} {
		if !strings.Contains(query, frag) {
			t.Errorf("query missing %q\nquery: %s", frag, query)
		}
	}
	if vars["owner"] != "delightiq" || vars["name"] != "diq-backend" {
		t.Errorf("variables = %v", vars)
	}
}

// TestFetchReviewCommitOidObjectWireShape pins the REAL GitHub wire
// shape (found in Task 14 acceptance against real PRs): the query
// aliases `commitOid: commit { oid }`, so GitHub returns commitOid as
// an OBJECT {"oid": "..."}, not a bare string. The canned stub
// scenarios use the bare-string form; both must decode to the same
// internal Review.CommitOid string.
func TestFetchReviewCommitOidObjectWireShape(t *testing.T) {
	dir := t.TempDir()
	pr := chunkPR(7002)
	pr["latestReviews"] = map[string]any{
		"nodes": []any{
			map[string]any{
				"author":      map[string]any{"login": "alice"},
				"state":       "APPROVED",
				"submittedAt": "2026-12-11T09:00:00Z",
				"commitOid":   map[string]any{"oid": "head7002aaaa"},
			},
		},
		"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
	}
	payload := map[string]any{
		"data": map[string]any{"repository": map[string]any{"p7002": pr}},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "001.json"), data, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	_ = setupFakeGH(t, dir)

	prs := mustFetch(t, NewClient(), "delightiq/diq-backend", []int{7002})
	if len(prs) != 1 || len(prs[0].LatestReviews) != 1 {
		t.Fatalf("prs = %+v, want 1 PR with 1 review", prs)
	}
	got := prs[0].LatestReviews[0]
	if got.CommitOid != "head7002aaaa" || got.AuthorLogin != "alice" || got.State != "APPROVED" {
		t.Errorf("review = %+v, want alice APPROVED at head7002aaaa (oid unwrapped from object)", got)
	}
}

func TestPaginationAcrossTwoPages(t *testing.T) {
	logPath := setupScenario(t, "pagination")

	prs := mustFetch(t, NewClient(), "delightiq/diq-backend", []int{7003})
	if len(prs) != 1 {
		t.Fatalf("got %d PRs, want 1", len(prs))
	}
	reviews := prs[0].LatestReviews
	if len(reviews) != 2 || reviews[0].AuthorLogin != "carol" || reviews[1].AuthorLogin != "dave" {
		t.Fatalf("reviews across pages = %+v, want carol then dave", reviews)
	}
	if reviews[1].State != "APPROVED" {
		t.Errorf("page-2 review = %+v", reviews[1])
	}

	invs := readInvocations(t, logPath)
	if len(invs) != 2 {
		t.Fatalf("invocations = %d, want 2 (initial + 1 follow-up)", len(invs))
	}
	query, vars := stdinPayload(t, invs[1])
	if vars["after"] != "REVIEWS_PAGE2" || vars["num"] != float64(7003) {
		t.Errorf("follow-up variables = %v, want after=REVIEWS_PAGE2 num=7003", vars)
	}
	if !strings.Contains(query, "latestReviews(first: 100, after: $after)") {
		t.Errorf("follow-up query missing paginated latestReviews:\n%s", query)
	}
}

func TestPaginationCapIsError(t *testing.T) {
	logPath := setupScenario(t, "pagination")
	c := NewClient()
	c.maxPages = 1 // page 1 already fetched; hasNextPage would need page 2

	_, err := c.FetchRepoPRs(context.Background(), "delightiq/diq-backend", []int{7003})
	if err == nil || !strings.Contains(err.Error(), "latestReviews pagination exceeded 1 pages") {
		t.Fatalf("err = %v, want pagination-cap error for latestReviews", err)
	}
	if invs := readInvocations(t, logPath); len(invs) != 1 {
		t.Errorf("invocations = %d, want 1 (cap hit before any follow-up fetch)", len(invs))
	}
}

func TestStatusContextMapping(t *testing.T) {
	setupScenario(t, "statuscontext")

	prs := mustFetch(t, NewClient(), "delightiq/diq-backend", []int{7004})
	checks := prs[0].Checks
	if len(checks) != 2 {
		t.Fatalf("checks = %+v, want 2", checks)
	}
	// StatusContext createdAt maps into internal completedAt (SPEC section 5).
	if c := checks[0]; c.Kind != "StatusContext" || c.Name != "ci/legacy" || c.State != "SUCCESS" ||
		!c.CompletedAt.Equal(parseTime(t, "2026-12-11T07:15:00Z")) {
		t.Errorf("check[0] = %+v", c)
	}
	if c := checks[1]; c.State != "PENDING" || !c.CompletedAt.Equal(parseTime(t, "2026-12-11T07:16:00Z")) {
		t.Errorf("check[1] = %+v", c)
	}
	// A StatusContext has no startedAt: the field stays zero (B3).
	for i, c := range checks {
		if !c.StartedAt.IsZero() {
			t.Errorf("check[%d].StartedAt = %v, want zero for StatusContext", i, c.StartedAt)
		}
	}
	// Null reviewDecision normalises to "".
	if prs[0].ReviewDecision != "" {
		t.Errorf("reviewDecision = %q, want empty for null", prs[0].ReviewDecision)
	}
}

func TestNullRollupEmptyChecks(t *testing.T) {
	setupScenario(t, "nullrollup")

	prs := mustFetch(t, NewClient(), "delightiq/diq-backend", []int{7005})
	if prs[0].Checks == nil || len(prs[0].Checks) != 0 {
		t.Errorf("checks = %#v, want empty non-nil slice for null rollup", prs[0].Checks)
	}
}

func TestNullAuthorTolerated(t *testing.T) {
	setupScenario(t, "nullauthor")

	prs := mustFetch(t, NewClient(), "delightiq/diq-backend", []int{7006})
	reviews := prs[0].LatestReviews
	if len(reviews) != 1 {
		t.Fatalf("reviews = %+v, want 1", reviews)
	}
	if reviews[0].AuthorLogin != "" || reviews[0].State != "CHANGES_REQUESTED" {
		t.Errorf("null-author review = %+v, want empty login tolerated", reviews[0])
	}
}

func TestChunkingOver100PRs(t *testing.T) {
	logPath := setupFakeGH(t, writeChunkScenario(t))

	numbers := rangeInts(1, 150)
	prs := mustFetch(t, NewClient(), "delightiq/diq-backend", numbers)
	if len(prs) != 150 {
		t.Fatalf("got %d PRs, want 150", len(prs))
	}
	for i, pr := range prs {
		if pr.Number != i+1 {
			t.Fatalf("prs[%d].Number = %d, want %d (input order preserved)", i, pr.Number, i+1)
		}
	}
	if prs[99].Title != "chunked PR 100" || prs[100].Title != "chunked PR 101" {
		t.Errorf("chunk boundary titles: %q / %q", prs[99].Title, prs[100].Title)
	}

	invs := readInvocations(t, logPath)
	if len(invs) != 2 {
		t.Fatalf("invocations = %d, want 2 chunks", len(invs))
	}
	q1, _ := stdinPayload(t, invs[0])
	q2, _ := stdinPayload(t, invs[1])
	if !strings.Contains(q1, "p100: pullRequest(number: 100)") || strings.Contains(q1, "p101:") {
		t.Errorf("first chunk query should hold PRs 1..100 only")
	}
	if !strings.Contains(q2, "p101: pullRequest(number: 101)") || !strings.Contains(q2, "p150: pullRequest(number: 150)") ||
		strings.Contains(q2, "p100:") {
		t.Errorf("second chunk query should hold PRs 101..150 only")
	}
}

func TestGhFailureSurfaced(t *testing.T) {
	setupScenario(t, "basic")
	t.Setenv("FAKEGH_FAIL_ON", "1")

	_, err := NewClient().FetchRepoPRs(context.Background(), "delightiq/diq-backend", []int{7002})
	if err == nil || !strings.Contains(err.Error(), "simulated gh failure") {
		t.Fatalf("err = %v, want simulated gh failure surfaced", err)
	}
}

func TestInvalidInputsMakeNoGhCall(t *testing.T) {
	logPath := setupScenario(t, "basic")
	c := NewClient()

	if _, err := c.FetchRepoPRs(context.Background(), "not-a-repo", []int{7002}); err == nil {
		t.Error("want error for repo without owner")
	}
	if _, err := c.FetchRepoPRs(context.Background(), "delightiq/diq-backend", []int{0}); err == nil {
		t.Error("want error for PR number 0")
	}
	if invs := readInvocations(t, logPath); len(invs) != 0 {
		t.Errorf("invocations = %d, want 0 for invalid inputs", len(invs))
	}
}

// TestCheckStartedAtYAMLOmitEmpty pins the B3 snapshot tags: a zero
// StartedAt (every StatusContext, every pre-B3 snapshot) marshals
// without a startedAt key, a set one round-trips, and the same
// holds for Review.AuthorKind.
func TestCheckStartedAtYAMLOmitEmpty(t *testing.T) {
	zero, err := yaml.Marshal(Check{Name: "ci", Kind: "StatusContext"})
	if err != nil {
		t.Fatalf("marshal zero check: %v", err)
	}
	if strings.Contains(string(zero), "startedAt") {
		t.Errorf("zero StartedAt marshaled a startedAt key:\n%s", zero)
	}

	started := parseTime(t, "2026-12-11T09:50:00Z")
	set, err := yaml.Marshal(Check{Name: "ci", Kind: "CheckRun", StartedAt: started})
	if err != nil {
		t.Fatalf("marshal started check: %v", err)
	}
	if !strings.Contains(string(set), "startedAt: 2026-12-11T09:50:00Z") {
		t.Errorf("set StartedAt missing from yaml:\n%s", set)
	}
	var back Check
	if err := yaml.Unmarshal(set, &back); err != nil {
		t.Fatalf("unmarshal check: %v", err)
	}
	if !back.StartedAt.Equal(started) {
		t.Errorf("round-trip StartedAt = %v, want %v", back.StartedAt, started)
	}

	revZero, err := yaml.Marshal(Review{AuthorLogin: "alice", State: "APPROVED"})
	if err != nil {
		t.Fatalf("marshal review: %v", err)
	}
	if strings.Contains(string(revZero), "authorKind") {
		t.Errorf("empty AuthorKind marshaled a key:\n%s", revZero)
	}
}
