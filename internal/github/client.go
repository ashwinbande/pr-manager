package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// GitHub reads via the owner's `gh` CLI only (SPEC section 5): one batched
// GraphQL query per repo per chunk of up to MaxPRsPerQuery PR numbers,
// every connection paginated first:100 with a hard page cap.
const (
	MaxPRsPerQuery        = 100
	MaxPagesPerConnection = 100
)

// Client fetches PR snapshots through `gh api graphql`. The zero value is
// usable; NewClient applies the SPEC defaults.
type Client struct {
	// maxPages is the pagination cap per connection per PR per fetch
	// (SPEC section 5). Tests narrow it to exercise the cap cheaply.
	maxPages int
}

func NewClient() *Client {
	return &Client{maxPages: MaxPagesPerConnection}
}

func (c *Client) pageCap() int {
	if c == nil || c.maxPages <= 0 {
		return MaxPagesPerConnection
	}
	return c.maxPages
}

// FetchRepoPRs fetches snapshots for the given PR numbers in repo
// ("owner/name"), in input order. Numbers are deduplicated (first
// occurrence wins) and chunked into queries of at most MaxPRsPerQuery.
// Any gh failure, GraphQL error, missing PR, or exceeded pagination cap
// is returned as an error — never a silent partial result.
func (c *Client) FetchRepoPRs(ctx context.Context, repo string, numbers []int) ([]PR, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	seen := make(map[int]bool, len(numbers))
	uniq := make([]int, 0, len(numbers))
	for _, n := range numbers {
		if n <= 0 {
			return nil, fmt.Errorf("invalid PR number %d for repo %s", n, repo)
		}
		if !seen[n] {
			seen[n] = true
			uniq = append(uniq, n)
		}
	}
	out := make([]PR, 0, len(uniq))
	for start := 0; start < len(uniq); start += MaxPRsPerQuery {
		end := min(start+MaxPRsPerQuery, len(uniq))
		prs, err := c.fetchChunk(ctx, owner, name, uniq[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, prs...)
	}
	return out, nil
}

func splitRepo(repo string) (owner, name string, err error) {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" ||
		strings.ContainsAny(repo, " \t\n") {
		return "", "", fmt.Errorf("invalid repo %q: want \"owner/name\"", repo)
	}
	return parts[0], parts[1], nil
}

func (c *Client) fetchChunk(ctx context.Context, owner, name string, numbers []int) ([]PR, error) {
	repo := owner + "/" + name
	var decoded struct {
		Data struct {
			Repository map[string]*rawPR `json:"repository"`
		} `json:"data"`
	}
	out, err := c.runGraphQL(ctx, repo, batchQuery(numbers), map[string]any{
		"owner": owner,
		"name":  name,
	})
	if err != nil {
		return nil, err
	}
	if err := decodeGraphQL(repo, out, &decoded); err != nil {
		return nil, err
	}
	if decoded.Data.Repository == nil {
		return nil, fmt.Errorf("%s: GraphQL response has no repository", repo)
	}

	prs := make([]PR, 0, len(numbers))
	for _, n := range numbers {
		raw := decoded.Data.Repository[fmt.Sprintf("p%d", n)]
		if raw == nil {
			return nil, fmt.Errorf("%s#%d: pull request not found in GraphQL response", repo, n)
		}
		pr, err := c.initialPR(ctx, owner, name, raw)
		if err != nil {
			return nil, err
		}
		prs = append(prs, pr)
	}
	return prs, nil
}

// initialPR normalises the first page of every connection, then follows
// pagination for any connection that reports more pages.
func (c *Client) initialPR(ctx context.Context, owner, name string, raw *rawPR) (PR, error) {
	pr := PR{
		Number:         raw.Number,
		Title:          raw.Title,
		URL:            raw.URL,
		AuthorLogin:    derefAuthorLogin(raw.Author),
		State:          raw.State,
		IsDraft:        raw.IsDraft,
		Mergeable:      raw.Mergeable,
		ReviewDecision: raw.ReviewDecision,
		HeadRefOid:     raw.HeadRefOid,
		BaseRefOid:     raw.BaseRefOid,
		BaseRefName:    raw.BaseRefName,
		HeadRefName:    raw.HeadRefName,
		CreatedAt:      raw.CreatedAt,
		UpdatedAt:      raw.UpdatedAt,
		Additions:      raw.Additions,
		Deletions:      raw.Deletions,
		ChangedFiles:   raw.ChangedFiles,
		Checks:         []Check{},
		LatestReviews:  []Review{},
		ReviewRequests: []ReviewRequest{},
	}

	// statusCheckRollup contexts (null rollup -> empty check list).
	checksPage := raw.headCheckPage()
	checks := make([]Check, 0, len(checksPage.nodes))
	for _, node := range checksPage.nodes {
		check, err := normalizeCheck(node)
		if err != nil {
			return PR{}, fmt.Errorf("%s#%d: %w", owner+"/"+name, raw.Number, err)
		}
		checks = append(checks, check)
	}
	pr.Checks = checks

	for _, r := range raw.LatestReviews.Nodes {
		pr.LatestReviews = append(pr.LatestReviews, normalizeReview(r))
	}
	for _, node := range raw.ReviewRequests.Nodes {
		if req, ok := normalizeRequest(node); ok {
			pr.ReviewRequests = append(pr.ReviewRequests, req)
		}
	}
	for _, th := range raw.ReviewThreads.Nodes {
		if !th.IsResolved {
			pr.UnresolvedThreadCount++
		}
	}

	// Follow each connection that has more pages, in a fixed order:
	// checks, latestReviews, reviewRequests, reviewThreads.
	if checksPage.info.HasNextPage {
		more, err := c.fetchAllCheckPages(ctx, owner, name, raw.Number, checksPage.info)
		if err != nil {
			return PR{}, err
		}
		pr.Checks = append(pr.Checks, more...)
	}
	if raw.LatestReviews.PageInfo.HasNextPage {
		more, err := c.fetchAllReviewPages(ctx, owner, name, raw.Number, raw.LatestReviews.PageInfo)
		if err != nil {
			return PR{}, err
		}
		pr.LatestReviews = append(pr.LatestReviews, more...)
	}
	if raw.ReviewRequests.PageInfo.HasNextPage {
		more, err := c.fetchAllRequestPages(ctx, owner, name, raw.Number, raw.ReviewRequests.PageInfo)
		if err != nil {
			return PR{}, err
		}
		pr.ReviewRequests = append(pr.ReviewRequests, more...)
	}
	if raw.ReviewThreads.PageInfo.HasNextPage {
		more, err := c.fetchAllThreadPages(ctx, owner, name, raw.Number, raw.ReviewThreads.PageInfo)
		if err != nil {
			return PR{}, err
		}
		for _, th := range more {
			if !th.IsResolved {
				pr.UnresolvedThreadCount++
			}
		}
	}
	return pr, nil
}

// --- pagination follow-ups -------------------------------------------------
// Each loop starts having already fetched page 1; pages counts every page
// fetched for that connection in this call, and the (cap+1)-th page is an
// error (SPEC section 5: never a silent truncation).

func (c *Client) fetchAllCheckPages(ctx context.Context, owner, name string, num int, info rawPageInfo) ([]Check, error) {
	var out []Check
	for pages := 1; info.HasNextPage; {
		if pages >= c.pageCap() {
			return nil, capError(owner, name, num, "statusCheckRollup.contexts", c.pageCap())
		}
		nodes, next, err := c.fetchCheckPage(ctx, owner, name, num, cursorOf(info))
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			check, err := normalizeCheck(node)
			if err != nil {
				return nil, fmt.Errorf("%s#%d: %w", owner+"/"+name, num, err)
			}
			out = append(out, check)
		}
		pages++
		info = next
	}
	return out, nil
}

func (c *Client) fetchAllReviewPages(ctx context.Context, owner, name string, num int, info rawPageInfo) ([]Review, error) {
	var out []Review
	for pages := 1; info.HasNextPage; {
		if pages >= c.pageCap() {
			return nil, capError(owner, name, num, "latestReviews", c.pageCap())
		}
		nodes, next, err := c.fetchReviewPage(ctx, owner, name, num, cursorOf(info))
		if err != nil {
			return nil, err
		}
		for _, r := range nodes {
			out = append(out, normalizeReview(r))
		}
		pages++
		info = next
	}
	return out, nil
}

func (c *Client) fetchAllRequestPages(ctx context.Context, owner, name string, num int, info rawPageInfo) ([]ReviewRequest, error) {
	var out []ReviewRequest
	for pages := 1; info.HasNextPage; {
		if pages >= c.pageCap() {
			return nil, capError(owner, name, num, "reviewRequests", c.pageCap())
		}
		nodes, next, err := c.fetchRequestPage(ctx, owner, name, num, cursorOf(info))
		if err != nil {
			return nil, err
		}
		for _, node := range nodes {
			if req, ok := normalizeRequest(node); ok {
				out = append(out, req)
			}
		}
		pages++
		info = next
	}
	return out, nil
}

func (c *Client) fetchAllThreadPages(ctx context.Context, owner, name string, num int, info rawPageInfo) ([]rawThread, error) {
	var out []rawThread
	for pages := 1; info.HasNextPage; {
		if pages >= c.pageCap() {
			return nil, capError(owner, name, num, "reviewThreads", c.pageCap())
		}
		nodes, next, err := c.fetchThreadPage(ctx, owner, name, num, cursorOf(info))
		if err != nil {
			return nil, err
		}
		out = append(out, nodes...)
		pages++
		info = next
	}
	return out, nil
}

func capError(owner, name string, num int, conn string, capPages int) error {
	return fmt.Errorf("%s#%d: %s pagination exceeded %d pages per connection per poll (refusing to truncate silently)",
		owner+"/"+name, num, conn, capPages)
}

// cursorOf returns the page cursor, or "" when hasNextPage came with no
// endCursor; fetchFollowUp turns that into an error (never a loop).
func cursorOf(info rawPageInfo) string {
	if info.EndCursor == nil {
		return ""
	}
	return *info.EndCursor
}

// --- one follow-up page per connection ------------------------------------

func (c *Client) fetchCheckPage(ctx context.Context, owner, name string, num int, after string) ([]rawCheckNode, rawPageInfo, error) {
	var decoded struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					Commits rawCommitsConnection `json:"commits"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := c.fetchFollowUp(ctx, owner, name, num, after, checksField(afterArg), &decoded); err != nil {
		return nil, rawPageInfo{}, err
	}
	conn := decoded.Data.Repository.PullRequest.Commits.headCheckPage()
	return conn.nodes, conn.info, nil
}

func (c *Client) fetchReviewPage(ctx context.Context, owner, name string, num int, after string) ([]rawReview, rawPageInfo, error) {
	var decoded struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					LatestReviews rawReviewConnection `json:"latestReviews"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := c.fetchFollowUp(ctx, owner, name, num, after, reviewsField(afterArg), &decoded); err != nil {
		return nil, rawPageInfo{}, err
	}
	conn := decoded.Data.Repository.PullRequest.LatestReviews
	return conn.Nodes, conn.PageInfo, nil
}

func (c *Client) fetchRequestPage(ctx context.Context, owner, name string, num int, after string) ([]rawRequestNode, rawPageInfo, error) {
	var decoded struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewRequests rawRequestConnection `json:"reviewRequests"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := c.fetchFollowUp(ctx, owner, name, num, after, requestsField(afterArg), &decoded); err != nil {
		return nil, rawPageInfo{}, err
	}
	conn := decoded.Data.Repository.PullRequest.ReviewRequests
	return conn.Nodes, conn.PageInfo, nil
}

func (c *Client) fetchThreadPage(ctx context.Context, owner, name string, num int, after string) ([]rawThread, rawPageInfo, error) {
	var decoded struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads rawThreadConnection `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := c.fetchFollowUp(ctx, owner, name, num, after, threadsField(afterArg), &decoded); err != nil {
		return nil, rawPageInfo{}, err
	}
	conn := decoded.Data.Repository.PullRequest.ReviewThreads
	return conn.Nodes, conn.PageInfo, nil
}

const afterArg = "$after"

// fetchFollowUp runs a single-PR, single-connection follow-up query and
// decodes the response into v (which must point at the envelope shape).
func (c *Client) fetchFollowUp(ctx context.Context, owner, name string, num int, after, field string, v any) error {
	if after == "" {
		return fmt.Errorf("%s#%d: connection reported hasNextPage but no endCursor", owner+"/"+name, num)
	}
	query := "query($owner: String!, $name: String!, $num: Int!, $after: String!) { " +
		"repository(owner: $owner, name: $name) { pullRequest(number: $num) { " + field + " } } }"
	out, err := c.runGraphQL(ctx, fmt.Sprintf("%s#%d", owner+"/"+name, num), query, map[string]any{
		"owner": owner,
		"name":  name,
		"num":   num,
		"after": after,
	})
	if err != nil {
		return err
	}
	if err := decodeGraphQL(owner+"/"+name, out, v); err != nil {
		return err
	}
	return nil
}

// --- query construction ----------------------------------------------------

const scalarFields = "number title url author { login } state isDraft mergeable reviewDecision " +
	"headRefOid baseRefOid baseRefName headRefName createdAt updatedAt additions deletions changedFiles"

// checkNodes selects the StatusCheckRollupContext union (SPEC section 5).
const checkNodes = "__typename " +
	"... on CheckRun { name status conclusion completedAt startedAt } " +
	"... on StatusContext { context state createdAt }"

const pageInfoFields = "pageInfo { hasNextPage endCursor }"

// checksField is the head commit's statusCheckRollup.contexts connection.
// after is "" for the first page or "$after" for a follow-up page.
func checksField(after string) string {
	arg := "first: 100"
	if after != "" {
		arg += ", after: " + after
	}
	return "commits(last: 1) { nodes { commit { statusCheckRollup { contexts(" + arg + ") { nodes { " +
		checkNodes + " } " + pageInfoFields + " } } } } }"
}

// commitOid: PullRequestReview has no commitOid scalar on GitHub; the
// oid lives under commit. Aliasing `commit { oid }` as commitOid yields
// the SPEC section 5 field name/semantics; on the wire GitHub returns
// it as an object {"oid": ...}, decoded by rawCommitOid below (the
// Task 3 manual proof PR had 0 reviews, so this shape went unseen
// until Task 14 acceptance).
func reviewsField(after string) string {
	arg := "first: 100"
	if after != "" {
		arg += ", after: " + after
	}
	return "latestReviews(" + arg + ") { nodes { author { __typename login } state submittedAt commitOid: commit { oid } } " +
		pageInfoFields + " }"
}

func requestsField(after string) string {
	arg := "first: 100"
	if after != "" {
		arg += ", after: " + after
	}
	// User/Team are the SPEC section 5 union members; Bot/Mannequin/
	// EnterpriseTeam are the union's other current members, selected so
	// a request for them is preserved distinctly instead of arriving
	// with no fields at all.
	return "reviewRequests(" + arg + ") { nodes { requestedReviewer { __typename " +
		"... on User { login } ... on Team { slug } " +
		"... on Bot { login } ... on Mannequin { login } ... on EnterpriseTeam { slug } } } " +
		pageInfoFields + " }"
}

func threadsField(after string) string {
	arg := "first: 100"
	if after != "" {
		arg += ", after: " + after
	}
	return "reviewThreads(" + arg + ") { nodes { isResolved } " + pageInfoFields + " }"
}

// batchQuery builds one query with a pullRequest alias per PR number:
// p<number>: pullRequest(number: <number>) { ... }.
func batchQuery(numbers []int) string {
	var b strings.Builder
	b.WriteString("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {")
	for _, n := range numbers {
		fmt.Fprintf(&b, " p%d: pullRequest(number: %d) { %s %s %s %s %s }",
			n, n, scalarFields, checksField(""), reviewsField(""), requestsField(""), threadsField(""))
	}
	b.WriteString(" } }")
	return b.String()
}

// --- gh execution ----------------------------------------------------------

func (c *Client) runGraphQL(ctx context.Context, label, query string, variables map[string]any) ([]byte, error) {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return nil, fmt.Errorf("encode GraphQL request for %s: %w", label, err)
	}
	cmd := exec.CommandContext(ctx, "gh", "api", "graphql", "--input", "-")
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("gh api graphql for %s: %w", label, ctxErr)
		}
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return nil, fmt.Errorf("gh api graphql for %s: %w: %s", label, err, truncate(detail, 500))
		}
		return nil, fmt.Errorf("gh api graphql for %s: %w", label, err)
	}
	return stdout.Bytes(), nil
}

func decodeGraphQL(label string, out []byte, v any) error {
	var probe struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		return fmt.Errorf("%s: decode GraphQL response: %w", label, err)
	}
	if len(probe.Errors) > 0 {
		msgs := make([]string, len(probe.Errors))
		for i, e := range probe.Errors {
			msgs[i] = e.Message
		}
		return fmt.Errorf("%s: GraphQL errors: %s", label, strings.Join(msgs, "; "))
	}
	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("%s: decode GraphQL response: %w", label, err)
	}
	return nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// --- raw wire shapes -------------------------------------------------------

type rawPageInfo struct {
	HasNextPage bool    `json:"hasNextPage"`
	EndCursor   *string `json:"endCursor"`
}

type rawPR struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
	State          string    `json:"state"`
	IsDraft        bool      `json:"isDraft"`
	Mergeable      string    `json:"mergeable"`
	ReviewDecision string    `json:"reviewDecision"`
	HeadRefOid     string    `json:"headRefOid"`
	BaseRefOid     string    `json:"baseRefOid"`
	BaseRefName    string    `json:"baseRefName"`
	HeadRefName    string    `json:"headRefName"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	Additions      int       `json:"additions"`
	Deletions      int       `json:"deletions"`
	ChangedFiles   int       `json:"changedFiles"`

	Commits        rawCommitsConnection `json:"commits"`
	LatestReviews  rawReviewConnection  `json:"latestReviews"`
	ReviewRequests rawRequestConnection `json:"reviewRequests"`
	ReviewThreads  rawThreadConnection  `json:"reviewThreads"`
}

type rawCommitsConnection struct {
	Nodes []rawCommitNode `json:"nodes"`
}

type rawCommitNode struct {
	Commit struct {
		StatusCheckRollup *rawRollup `json:"statusCheckRollup"`
	} `json:"commit"`
}

type rawRollup struct {
	Contexts rawCheckConnection `json:"contexts"`
}

type rawCheckConnection struct {
	Nodes    []rawCheckNode `json:"nodes"`
	PageInfo rawPageInfo    `json:"pageInfo"`
}

type checkPage struct {
	nodes []rawCheckNode
	info  rawPageInfo
}

// headCheckPage returns the head (last) commit's rollup contexts. No
// commits or a null rollup yields an empty page with no next page.
func (c rawCommitsConnection) headCheckPage() checkPage {
	if len(c.Nodes) == 0 {
		return checkPage{nodes: []rawCheckNode{}}
	}
	rollup := c.Nodes[len(c.Nodes)-1].Commit.StatusCheckRollup
	if rollup == nil {
		return checkPage{nodes: []rawCheckNode{}}
	}
	nodes := rollup.Contexts.Nodes
	if nodes == nil {
		nodes = []rawCheckNode{}
	}
	return checkPage{nodes: nodes, info: rollup.Contexts.PageInfo}
}

func (p *rawPR) headCheckPage() checkPage { return p.Commits.headCheckPage() }

type rawCheckNode struct {
	Typename string `json:"__typename"`

	// CheckRun
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	CompletedAt *time.Time `json:"completedAt"`
	StartedAt   *time.Time `json:"startedAt"`

	// StatusContext
	Context   string     `json:"context"`
	State     string     `json:"state"`
	CreatedAt *time.Time `json:"createdAt"`
}

type rawReviewConnection struct {
	Nodes    []rawReview `json:"nodes"`
	PageInfo rawPageInfo `json:"pageInfo"`
}

type rawReview struct {
	Author *struct {
		Typename string `json:"__typename"`
		Login    string `json:"login"`
	} `json:"author"`
	State       string       `json:"state"`
	SubmittedAt *time.Time   `json:"submittedAt"`
	CommitOid   rawCommitOid `json:"commitOid"`
}

// rawCommitOid decodes the latestReviews commitOid wire value. Real
// GitHub returns an OBJECT here because the query aliases
// `commitOid: commit { oid }` (PullRequestReview has no commitOid
// scalar): {"oid": "..."}. The canned stub scenarios used a bare
// string. Accept both at this raw layer only; the internal
// Review.CommitOid stays a plain string (Task 14 acceptance found
// the object form against real PRs, where every repo with reviews
// failed to decode).
type rawCommitOid string

func (c *rawCommitOid) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*c = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*c = rawCommitOid(s)
		return nil
	}
	var obj struct {
		Oid string `json:"oid"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*c = rawCommitOid(obj.Oid)
	return nil
}

type rawRequestConnection struct {
	Nodes    []rawRequestNode `json:"nodes"`
	PageInfo rawPageInfo      `json:"pageInfo"`
}

type rawRequestNode struct {
	RequestedReviewer rawReviewer `json:"requestedReviewer"`
}

type rawReviewer struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
	Slug     string `json:"slug"`
}

type rawThreadConnection struct {
	Nodes    []rawThread `json:"nodes"`
	PageInfo rawPageInfo `json:"pageInfo"`
}

type rawThread struct {
	IsResolved bool `json:"isResolved"`
}

// --- normalisation ---------------------------------------------------------

func normalizeCheck(node rawCheckNode) (Check, error) {
	switch node.Typename {
	case "CheckRun":
		check := Check{
			Name:       node.Name,
			Kind:       node.Typename,
			Status:     node.Status,
			Conclusion: derefStr(node.Conclusion),
		}
		if node.CompletedAt != nil {
			check.CompletedAt = *node.CompletedAt
		}
		if node.StartedAt != nil {
			check.StartedAt = *node.StartedAt
		}
		return check, nil
	case "StatusContext":
		check := Check{
			Name:  node.Context,
			Kind:  node.Typename,
			State: node.State,
		}
		// SPEC section 5: a StatusContext's createdAt maps into the
		// internal completedAt.
		if node.CreatedAt != nil {
			check.CompletedAt = *node.CreatedAt
		}
		return check, nil
	default:
		return Check{}, fmt.Errorf("unknown statusCheckRollup context type %q", node.Typename)
	}
}

func normalizeReview(r rawReview) Review {
	review := Review{
		State:     r.State,
		CommitOid: string(r.CommitOid),
	}
	if r.Author != nil {
		review.AuthorLogin = r.Author.Login
		review.AuthorKind = r.Author.Typename
	}
	if r.SubmittedAt != nil {
		review.SubmittedAt = *r.SubmittedAt
	}
	return review
}

// normalizeRequest preserves the reviewer union distinctly. A node with
// no __typename (null requestedReviewer) is skipped rather than counted
// as a pending request with no identity.
func normalizeRequest(node rawRequestNode) (ReviewRequest, bool) {
	rr := node.RequestedReviewer
	if rr.Typename == "" {
		return ReviewRequest{}, false
	}
	return ReviewRequest{Kind: rr.Typename, Login: rr.Login, Slug: rr.Slug}, true
}

func derefAuthorLogin(a *struct {
	Login string `json:"login"`
}) string {
	if a == nil {
		return ""
	}
	return a.Login
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
