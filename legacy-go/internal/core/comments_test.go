package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/github"
)

func commentsFixture() github.PullRequestComments {
	at := func(h int) time.Time { return time.Date(2026, 12, 11, h, 0, 0, 0, time.UTC) }
	sub := at(10)
	return github.PullRequestComments{
		Comments: []github.ConversationComment{
			{ID: "IC2", Author: "erin", Body: "latest comment", CreatedAt: at(12)},
			{ID: "IC1", Author: "alice", Body: "earliest comment", CreatedAt: at(8)},
		},
		Reviews: []github.ReviewBody{
			{ID: "PR1", Author: "bob", Body: "review body", State: "COMMENTED", SubmittedAt: &sub},
		},
		Threads: []github.ReviewThread{
			{ID: "RT1", IsResolved: false, Path: "a.go", Line: 7, Comments: []github.ThreadMessage{
				{ID: "TC1", Author: "carol", Body: "root", CreatedAt: at(9)},
				{ID: "TC2", Author: "alice", Body: "reply", CreatedAt: at(9).Add(5 * time.Minute)},
			}},
			{ID: "RT2", IsResolved: true, Path: "b.go", Comments: []github.ThreadMessage{
				{ID: "TC3", Author: "dan", Body: "done", CreatedAt: at(11)},
			}},
		},
	}
}

func TestListPRCommentsMergesChronologically(t *testing.T) {
	fake := &fakeGitHubOps{fetchedComments: commentsFixture()}
	svc, _ := newWriteService(t, fake, "")
	view, err := svc.ListPRComments(context.Background(), writeRef7002)
	if err != nil {
		t.Fatalf("ListPRComments: %v", err)
	}
	if fake.fetchCommentsCalls != 1 {
		t.Fatalf("fetch calls = %d, want 1", fake.fetchCommentsCalls)
	}
	if view.UnresolvedThreads != 1 {
		t.Fatalf("unresolved = %d, want 1", view.UnresolvedThreads)
	}
	var kinds []string
	for _, it := range view.Items {
		kinds = append(kinds, it.Kind+":"+it.Body)
	}
	want := []string{"comment:earliest comment", "thread:root", "review:review body", "thread:done", "comment:latest comment"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", kinds, want)
	}
	thread := view.Items[1]
	if thread.ThreadID != "RT1" || thread.Path != "a.go" || thread.Line != 7 || len(thread.Replies) != 2 || thread.Replies[1].Body != "reply" {
		t.Fatalf("thread item = %+v", thread)
	}
}

func TestPostTopLevelCommentUsesIssueComment(t *testing.T) {
	fake := &fakeGitHubOps{}
	svc, _ := newWriteService(t, fake, "")
	text := "hello conversation"
	res, err := svc.PostTopLevelComment(context.Background(), writeRef7002, BodyInput{Text: &text})
	if err != nil {
		t.Fatalf("PostTopLevelComment: %v", err)
	}
	if res.Operation != "comment" {
		t.Fatalf("operation = %q", res.Operation)
	}
	if fake.issueCommentCalls != 1 || fake.issueCommentBodyText != "hello conversation" || fake.commentCalls != 0 {
		t.Fatalf("issue=%d body=%q reviewComment=%d", fake.issueCommentCalls, fake.issueCommentBodyText, fake.commentCalls)
	}
}

func TestReplyToThreadValidationAndCall(t *testing.T) {
	fake := &fakeGitHubOps{}
	svc, _ := newWriteService(t, fake, "")
	text := "a reply"

	if _, err := svc.ReplyToThread(context.Background(), writeRef7002, "", BodyInput{Text: &text}); err == nil {
		t.Fatal("empty thread id: want error")
	}
	if _, err := svc.ReplyToThread(context.Background(), writeRef7002, "RT1", BodyInput{}); err == nil {
		t.Fatal("missing body: want error")
	}
	if fake.replyCalls != 0 {
		t.Fatalf("validation failures called reply %d times", fake.replyCalls)
	}
	res, err := svc.ReplyToThread(context.Background(), writeRef7002, "RT1", BodyInput{Text: &text})
	if err != nil {
		t.Fatalf("ReplyToThread: %v", err)
	}
	if res.ThreadID != "RT1" || fake.replyCalls != 1 || fake.replyThreadID != "RT1" || fake.replyBody != "a reply" {
		t.Fatalf("res=%+v calls=%d thread=%q body=%q", res, fake.replyCalls, fake.replyThreadID, fake.replyBody)
	}
}
