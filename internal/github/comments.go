package github

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Live PR conversation fetch + thread reply (comments drawer). Unlike
// the poll snapshot (SPEC section 5 retains only review author/state
// and an unresolved count), this is fetched live on drawer open —
// like DiffPR — so bodies/thread ids never enter state.yaml.

// ConversationComment is one top-level PR conversation comment.
type ConversationComment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	URL       string    `json:"url"`
}

// ReviewBody is one submitted review with its body.
type ReviewBody struct {
	ID          string     `json:"id"`
	Author      string     `json:"author"`
	Body        string     `json:"body"`
	State       string     `json:"state"`
	SubmittedAt *time.Time `json:"submitted_at,omitempty"`
	URL         string     `json:"url"`
}

// ThreadMessage is one comment inside a review thread.
type ThreadMessage struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	URL       string    `json:"url"`
}

// ReviewThread is one file-anchored review thread.
type ReviewThread struct {
	ID         string          `json:"id"`
	IsResolved bool            `json:"is_resolved"`
	Path       string          `json:"path"`
	Line       int             `json:"line,omitempty"`
	Comments   []ThreadMessage `json:"comments"`
}

// PullRequestComments is the live conversation for one PR.
type PullRequestComments struct {
	Comments []ConversationComment `json:"comments"`
	Reviews  []ReviewBody          `json:"reviews"`
	Threads  []ReviewThread        `json:"threads"`
}

type rawActor struct {
	Login string `json:"login"`
}

func actorLogin(a *rawActor) string {
	if a == nil {
		return ""
	}
	return a.Login
}

type rawConversationComment struct {
	ID        string    `json:"id"`
	Author    *rawActor `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	URL       string    `json:"url"`
}

type rawReviewBody struct {
	ID          string     `json:"id"`
	Author      *rawActor  `json:"author"`
	Body        string     `json:"body"`
	State       string     `json:"state"`
	SubmittedAt *time.Time `json:"submittedAt"`
	URL         string     `json:"url"`
}

type rawThreadComment struct {
	ID        string    `json:"id"`
	Author    *rawActor `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	URL       string    `json:"url"`
}

type rawCommentThread struct {
	ID         string `json:"id"`
	IsResolved bool   `json:"isResolved"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Comments   struct {
		Nodes []rawThreadComment `json:"nodes"`
	} `json:"comments"`
}

const conversationCommentsField = "comments(first: 100) { nodes { id author { login } body createdAt updatedAt url } " + pageInfoFields + " }"
const reviewBodiesField = "reviews(first: 100) { nodes { id author { login } body state submittedAt url } " + pageInfoFields + " }"
const commentThreadsField = "reviewThreads(first: 100) { nodes { id isResolved path line comments(first: 100) { nodes { id author { login } body createdAt url } } } " + pageInfoFields + " }"

func convWithAfter(field string) string {
	return strings.Replace(field, "(first: 100)", "(first: 100, after: $after)", 1)
}

type rawCommentsPR struct {
	Comments struct {
		Nodes    []rawConversationComment `json:"nodes"`
		PageInfo rawPageInfo              `json:"pageInfo"`
	} `json:"comments"`
	Reviews struct {
		Nodes    []rawReviewBody `json:"nodes"`
		PageInfo rawPageInfo     `json:"pageInfo"`
	} `json:"reviews"`
	ReviewThreads struct {
		Nodes    []rawCommentThread `json:"nodes"`
		PageInfo rawPageInfo        `json:"pageInfo"`
	} `json:"reviewThreads"`
}

// FetchPullRequestComments fetches conversation comments, review
// bodies and review threads for one PR via GraphQL, paginating each
// connection with the standard page cap.
func (c *Client) FetchPullRequestComments(ctx context.Context, repo string, number int) (PullRequestComments, error) {
	if err := validateRepoNumber(repo, number); err != nil {
		return PullRequestComments{}, err
	}
	owner, name, err := splitRepo(repo)
	if err != nil {
		return PullRequestComments{}, err
	}
	query := "query($owner: String!, $name: String!, $num: Int!) { repository(owner: $owner, name: $name) { pullRequest(number: $num) { " +
		conversationCommentsField + " " + reviewBodiesField + " " + commentThreadsField + " } } }"
	var decoded struct {
		Data struct {
			Repository struct {
				PullRequest rawCommentsPR `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	out, err := c.runGraphQL(ctx, fmt.Sprintf("%s#%d", repo, number), query, map[string]any{
		"owner": owner, "name": name, "num": number,
	})
	if err != nil {
		return PullRequestComments{}, err
	}
	if err := decodeGraphQL(repo, out, &decoded); err != nil {
		return PullRequestComments{}, err
	}
	raw := decoded.Data.Repository.PullRequest
	result := PullRequestComments{
		Comments: []ConversationComment{}, Reviews: []ReviewBody{}, Threads: []ReviewThread{},
	}
	for _, n := range raw.Comments.Nodes {
		result.Comments = append(result.Comments, normalizeConversation(n))
	}
	for _, n := range raw.Reviews.Nodes {
		result.Reviews = append(result.Reviews, normalizeReviewBody(n))
	}
	for _, n := range raw.ReviewThreads.Nodes {
		result.Threads = append(result.Threads, normalizeThread(n))
	}
	// Pagination follow-ups, fixed order: comments, reviews, threads.
	if raw.Comments.PageInfo.HasNextPage {
		more, err := c.fetchConversationPages(ctx, owner, name, number, raw.Comments.PageInfo)
		if err != nil {
			return PullRequestComments{}, err
		}
		result.Comments = append(result.Comments, more...)
	}
	if raw.Reviews.PageInfo.HasNextPage {
		more, err := c.fetchReviewBodyPages(ctx, owner, name, number, raw.Reviews.PageInfo)
		if err != nil {
			return PullRequestComments{}, err
		}
		result.Reviews = append(result.Reviews, more...)
	}
	if raw.ReviewThreads.PageInfo.HasNextPage {
		more, err := c.fetchCommentThreadPages(ctx, owner, name, number, raw.ReviewThreads.PageInfo)
		if err != nil {
			return PullRequestComments{}, err
		}
		result.Threads = append(result.Threads, more...)
	}
	return result, nil
}

func normalizeConversation(n rawConversationComment) ConversationComment {
	return ConversationComment{ID: n.ID, Author: actorLogin(n.Author), Body: n.Body, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, URL: n.URL}
}

func normalizeReviewBody(n rawReviewBody) ReviewBody {
	return ReviewBody{ID: n.ID, Author: actorLogin(n.Author), Body: n.Body, State: n.State, SubmittedAt: n.SubmittedAt, URL: n.URL}
}

func normalizeThread(n rawCommentThread) ReviewThread {
	out := ReviewThread{ID: n.ID, IsResolved: n.IsResolved, Path: n.Path, Line: n.Line, Comments: []ThreadMessage{}}
	for _, cm := range n.Comments.Nodes {
		out.Comments = append(out.Comments, ThreadMessage{ID: cm.ID, Author: actorLogin(cm.Author), Body: cm.Body, CreatedAt: cm.CreatedAt, URL: cm.URL})
	}
	return out
}

func (c *Client) fetchConversationPages(ctx context.Context, owner, name string, num int, info rawPageInfo) ([]ConversationComment, error) {
	var out []ConversationComment
	for pages := 1; info.HasNextPage; {
		if pages >= c.pageCap() {
			return nil, capError(owner, name, num, "comments", c.pageCap())
		}
		var decoded struct {
			Data struct {
				Repository struct {
					PullRequest struct {
						Comments struct {
							Nodes    []rawConversationComment `json:"nodes"`
							PageInfo rawPageInfo              `json:"pageInfo"`
						} `json:"comments"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := c.fetchFollowUp(ctx, owner, name, num, cursorOf(info), convWithAfter(conversationCommentsField), &decoded); err != nil {
			return nil, err
		}
		for _, n := range decoded.Data.Repository.PullRequest.Comments.Nodes {
			out = append(out, normalizeConversation(n))
		}
		pages++
		info = decoded.Data.Repository.PullRequest.Comments.PageInfo
	}
	return out, nil
}

func (c *Client) fetchReviewBodyPages(ctx context.Context, owner, name string, num int, info rawPageInfo) ([]ReviewBody, error) {
	var out []ReviewBody
	for pages := 1; info.HasNextPage; {
		if pages >= c.pageCap() {
			return nil, capError(owner, name, num, "reviews", c.pageCap())
		}
		var decoded struct {
			Data struct {
				Repository struct {
					PullRequest struct {
						Reviews struct {
							Nodes    []rawReviewBody `json:"nodes"`
							PageInfo rawPageInfo     `json:"pageInfo"`
						} `json:"reviews"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := c.fetchFollowUp(ctx, owner, name, num, cursorOf(info), convWithAfter(reviewBodiesField), &decoded); err != nil {
			return nil, err
		}
		for _, n := range decoded.Data.Repository.PullRequest.Reviews.Nodes {
			out = append(out, normalizeReviewBody(n))
		}
		pages++
		info = decoded.Data.Repository.PullRequest.Reviews.PageInfo
	}
	return out, nil
}

func (c *Client) fetchCommentThreadPages(ctx context.Context, owner, name string, num int, info rawPageInfo) ([]ReviewThread, error) {
	var out []ReviewThread
	for pages := 1; info.HasNextPage; {
		if pages >= c.pageCap() {
			return nil, capError(owner, name, num, "reviewThreads", c.pageCap())
		}
		var decoded struct {
			Data struct {
				Repository struct {
					PullRequest struct {
						ReviewThreads struct {
							Nodes    []rawCommentThread `json:"nodes"`
							PageInfo rawPageInfo        `json:"pageInfo"`
						} `json:"reviewThreads"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := c.fetchFollowUp(ctx, owner, name, num, cursorOf(info), convWithAfter(commentThreadsField), &decoded); err != nil {
			return nil, err
		}
		for _, n := range decoded.Data.Repository.PullRequest.ReviewThreads.Nodes {
			out = append(out, normalizeThread(n))
		}
		pages++
		info = decoded.Data.Repository.PullRequest.ReviewThreads.PageInfo
	}
	return out, nil
}

// ReplyToThread posts a reply inside a review thread via the
// addPullRequestReviewThreadReply mutation. Body travels in the
// GraphQL variables JSON on stdin, never in argv.
func (c *Client) ReplyToThread(ctx context.Context, threadID, body string) error {
	if strings.TrimSpace(threadID) == "" {
		return fmt.Errorf("reply requires a thread id")
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("reply requires a body")
	}
	query := "mutation($threadId: ID!, $body: String!) { addPullRequestReviewThreadReply(input: {pullRequestReviewThreadId: $threadId, body: $body}) { comment { id } } }"
	_, err := c.runGraphQL(ctx, "reply", query, map[string]any{"threadId": threadID, "body": body})
	return err
}

// CreateIssueComment posts a top-level conversation comment via
// `gh pr comment --body-file` (distinct from `gh pr review
// --comment`, which submits a COMMENTED review).
func (c *Client) CreateIssueComment(ctx context.Context, repo string, number int, bodyFile string) error {
	if err := validateRepoNumber(repo, number); err != nil {
		return err
	}
	if bodyFile == "" {
		return fmt.Errorf("comment on %s#%d requires a body file", repo, number)
	}
	_, err := c.runGH(ctx, "pr", "comment", prNumberArg(number), "--repo", repo, "--body-file", bodyFile)
	return err
}
