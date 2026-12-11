package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const commentsResponse = `{"data":{"repository":{"pullRequest":{
"comments":{"nodes":[
 {"id":"IC1","author":{"login":"alice"},"body":"top level hello","createdAt":"2026-12-11T08:00:00Z","updatedAt":"2026-12-11T08:00:00Z","url":"https://example/1"},
 {"id":"IC2","author":null,"body":"ghost comment","createdAt":"2026-12-11T09:00:00Z","updatedAt":"2026-12-11T09:00:00Z","url":"https://example/2"}
],"pageInfo":{"hasNextPage":false,"endCursor":null}},
"reviews":{"nodes":[
 {"id":"PR1","author":{"login":"bob"},"body":"review body text","state":"CHANGES_REQUESTED","submittedAt":"2026-12-11T10:00:00Z","url":"https://example/3"}
],"pageInfo":{"hasNextPage":false,"endCursor":null}},
"reviewThreads":{"nodes":[
 {"id":"RT1","isResolved":false,"path":"a.go","line":7,"comments":{"nodes":[
   {"id":"TC1","author":{"login":"carol"},"body":"thread root","createdAt":"2026-12-11T11:00:00Z","url":"https://example/4"},
   {"id":"TC2","author":{"login":"alice"},"body":"thread reply","createdAt":"2026-12-11T11:05:00Z","url":"https://example/5"}
 ]}},
 {"id":"RT2","isResolved":true,"path":"b.go","line":0,"comments":{"nodes":[
   {"id":"TC3","author":{"login":"dan"},"body":"done thread","createdAt":"2026-12-11T12:00:00Z","url":"https://example/6"}
 ]}}
],"pageInfo":{"hasNextPage":false,"endCursor":null}}
}}}}`

func TestFetchPullRequestCommentsParsesAllConnections(t *testing.T) {
	logPath := setupFakeGH(t, writeResponsesDir(t, commentsResponse))

	got, err := NewClient().FetchPullRequestComments(context.Background(), "delightiq/diq-backend", 7002)
	if err != nil {
		t.Fatalf("FetchPullRequestComments: %v", err)
	}
	if len(got.Comments) != 2 || got.Comments[0].Author != "alice" || got.Comments[0].Body != "top level hello" {
		t.Fatalf("comments = %+v", got.Comments)
	}
	if got.Comments[1].Author != "" {
		t.Errorf("null author = %q, want empty", got.Comments[1].Author)
	}
	if len(got.Reviews) != 1 || got.Reviews[0].State != "CHANGES_REQUESTED" || got.Reviews[0].Body != "review body text" {
		t.Fatalf("reviews = %+v", got.Reviews)
	}
	if len(got.Threads) != 2 || got.Threads[0].Path != "a.go" || got.Threads[0].Line != 7 || len(got.Threads[0].Comments) != 2 {
		t.Fatalf("threads = %+v", got.Threads)
	}
	if got.Threads[1].IsResolved != true {
		t.Errorf("thread[1] resolved = false, want true")
	}
	invs := readInvocations(t, logPath)
	if len(invs) != 1 {
		t.Fatalf("invocations = %d, want 1", len(invs))
	}
	query, vars := stdinPayload(t, invs[0])
	for _, want := range []string{"comments(first: 100)", "reviews(first: 100)", "reviewThreads(first: 100)", "isResolved"} {
		if !strings.Contains(query, want) {
			t.Errorf("query missing %q", want)
		}
	}
	if vars["num"] != float64(7002) {
		t.Errorf("variables num = %v", vars["num"])
	}
}

func TestReplyToThreadMutationBodyNotInArgv(t *testing.T) {
	logPath := setupFakeGH(t, writeResponsesDir(t, `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"TC9"}}}}`))

	if err := NewClient().ReplyToThread(context.Background(), "RT1", "secret reply body"); err != nil {
		t.Fatalf("ReplyToThread: %v", err)
	}
	invs := readInvocations(t, logPath)
	if len(invs) != 1 {
		t.Fatalf("invocations = %d, want 1", len(invs))
	}
	if strings.Contains(invs[0].argv, "secret reply body") {
		t.Fatalf("body leaked into argv: %s", invs[0].argv)
	}
	query, vars := stdinPayload(t, invs[0])
	if !strings.Contains(query, "addPullRequestReviewThreadReply") {
		t.Errorf("query = %q, want reply mutation", query)
	}
	if vars["threadId"] != "RT1" || vars["body"] != "secret reply body" {
		t.Errorf("variables = %v", vars)
	}
}

func TestCreateIssueCommentArgvUsesBodyFile(t *testing.T) {
	logPath := setupFakeGH(t, writeResponsesDir(t, "https://example/comment\n"))
	dir := t.TempDir()
	bodyFile := filepath.Join(dir, "body.md")
	if err := os.WriteFile(bodyFile, []byte("top level body"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewClient().CreateIssueComment(context.Background(), "delightiq/diq-backend", 7002, bodyFile); err != nil {
		t.Fatalf("CreateIssueComment: %v", err)
	}
	invs := readInvocations(t, logPath)
	want := "pr comment 7002 --repo delightiq/diq-backend --body-file " + bodyFile
	if len(invs) != 1 || invs[0].argv != want {
		t.Fatalf("argv = %v, want [%s]", argvOf(invs), want)
	}
	if strings.Contains(invs[0].argv, "top level body") {
		t.Fatalf("body leaked into argv: %s", invs[0].argv)
	}
}
