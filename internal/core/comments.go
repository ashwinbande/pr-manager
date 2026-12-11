package core

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Live PR conversation (comments drawer): read + top-level comment +
// thread reply. Fetched live per open (like DiffPR); nothing here is
// persisted to state.yaml.

// TimelineItem is one chronological entry in the merged conversation:
// a top-level comment, a review body, or a review thread (with its
// replies). Kind is "comment" | "review" | "thread".
type TimelineItem struct {
	Kind      string          `json:"kind"`
	ID        string          `json:"id,omitempty"`
	Author    string          `json:"author"`
	Body      string          `json:"body"`
	CreatedAt time.Time       `json:"created_at"`
	URL       string          `json:"url,omitempty"`
	State     string          `json:"state,omitempty"` // reviews only
	ThreadID  string          `json:"thread_id,omitempty"`
	Path      string          `json:"path,omitempty"`
	Line      int             `json:"line,omitempty"`
	Resolved  bool            `json:"resolved,omitempty"`
	Replies   []TimelineReply `json:"replies,omitempty"`
}

type TimelineReply struct {
	ID        string    `json:"id,omitempty"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	URL       string    `json:"url,omitempty"`
}

// CommentsView is the merged chronological conversation for one PR.
type CommentsView struct {
	PR                PR             `json:"pr"`
	Items             []TimelineItem `json:"items"`
	UnresolvedThreads int            `json:"unresolved_threads"`
}

// ReplyResult is the outcome of a thread reply.
type ReplyResult struct {
	PR       PR     `json:"pr"`
	ThreadID string `json:"thread_id"`
}

// ListPRComments fetches the live merged conversation for ref.
func (s *Service) ListPRComments(ctx context.Context, ref PRRef) (CommentsView, error) {
	if err := s.requireStore(); err != nil {
		return CommentsView{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return CommentsView{}, err
	}
	fetched, err := s.githubOps().FetchPullRequestComments(ctx, resolved.PR.Repo, resolved.PR.Number)
	if err != nil {
		return CommentsView{}, ghFailure(err)
	}
	view := CommentsView{PR: resolved.PR, Items: []TimelineItem{}}
	for _, cm := range fetched.Comments {
		view.Items = append(view.Items, TimelineItem{
			Kind: "comment", ID: cm.ID, Author: cm.Author, Body: cm.Body,
			CreatedAt: cm.CreatedAt, URL: cm.URL,
		})
	}
	for _, rv := range fetched.Reviews {
		t := time.Time{}
		if rv.SubmittedAt != nil {
			t = *rv.SubmittedAt
		}
		view.Items = append(view.Items, TimelineItem{
			Kind: "review", ID: rv.ID, Author: rv.Author, Body: rv.Body,
			CreatedAt: t, URL: rv.URL, State: rv.State,
		})
	}
	for _, th := range fetched.Threads {
		if !th.IsResolved {
			view.UnresolvedThreads++
		}
		item := TimelineItem{
			Kind: "thread", ThreadID: th.ID, Path: th.Path, Line: th.Line,
			Resolved: th.IsResolved, Replies: []TimelineReply{},
		}
		for i, cm := range th.Comments {
			if i == 0 {
				item.Author = cm.Author
				item.Body = cm.Body
				item.CreatedAt = cm.CreatedAt
				item.URL = cm.URL
				item.ID = cm.ID
			}
			item.Replies = append(item.Replies, TimelineReply{
				ID: cm.ID, Author: cm.Author, Body: cm.Body, CreatedAt: cm.CreatedAt, URL: cm.URL,
			})
		}
		view.Items = append(view.Items, item)
	}
	sort.SliceStable(view.Items, func(i, j int) bool {
		return view.Items[i].CreatedAt.Before(view.Items[j].CreatedAt)
	})
	return view, nil
}

// PostTopLevelComment posts a plain conversation comment (not a
// review) via `gh pr comment --body-file`. Body required.
func (s *Service) PostTopLevelComment(ctx context.Context, ref PRRef, body BodyInput) (ReviewResult, error) {
	if err := s.requireStore(); err != nil {
		return ReviewResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ReviewResult{}, err
	}
	path, cleanup, err := prepareBodyFile(body, true)
	if err != nil {
		return ReviewResult{}, err
	}
	defer cleanup()
	if err := s.githubOps().CreateIssueComment(ctx, resolved.PR.Repo, resolved.PR.Number, path); err != nil {
		return ReviewResult{}, ghFailure(err)
	}
	s.SignalDaemon()
	return ReviewResult{PR: resolved.PR, Operation: "comment"}, nil
}

// ReplyToThread posts body into review thread threadID. Body required.
// Ref is resolved for the result shape; the mutation needs only the
// thread node id.
func (s *Service) ReplyToThread(ctx context.Context, ref PRRef, threadID string, body BodyInput) (ReplyResult, error) {
	if err := s.requireStore(); err != nil {
		return ReplyResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(threadID) == "" {
		return ReplyResult{}, usageError(CodeMissingBody, "reply requires a thread id", "Pass a thread id from 'pr comments --json'")
	}
	text, err := bodyText(body)
	if err != nil {
		return ReplyResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ReplyResult{}, err
	}
	if err := s.githubOps().ReplyToThread(ctx, threadID, text); err != nil {
		return ReplyResult{}, ghFailure(err)
	}
	s.SignalDaemon()
	return ReplyResult{PR: resolved.PR, ThreadID: threadID}, nil
}

func bodyText(body BodyInput) (string, error) {
	if body.Text != nil && body.File != "" {
		return "", usageError(CodeInvalidBody, "pass only one of --body or --body-file", "")
	}
	if body.Text != nil {
		if strings.TrimSpace(*body.Text) == "" {
			return "", usageError(CodeMissingBody, "reply requires a body: pass --body <text> or --body-file <path>", "Pass --body <text> or --body-file <path>")
		}
		return *body.Text, nil
	}
	if body.File != "" {
		data, err := os.ReadFile(body.File)
		if err != nil {
			return "", usageError(CodeInvalidBody, fmt.Sprintf("body file %q: %v", body.File, err), "Pass an existing readable file with --body-file")
		}
		if strings.TrimSpace(string(data)) == "" {
			return "", usageError(CodeMissingBody, "reply body is empty", "Pass a non-empty --body-file")
		}
		return string(data), nil
	}
	return "", usageError(CodeMissingBody, "reply requires a body: pass --body <text> or --body-file <path>", "Pass --body <text> or --body-file <path>")
}
