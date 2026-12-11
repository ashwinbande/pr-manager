package github

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// GitHub writes via the owner's `gh` CLI (SPEC sections 11-12; Task 11):
// exact argv mechanisms, bodies only ever by --body-file path (never
// interpolated into argv or a shell string), and stderr sanitised the
// way doctor handles auth output (condensed to one line, token/scope
// lines dropped, token-shaped substrings redacted, length capped) so a
// gh failure surfaced to the user can never carry token scopes.

var tokenLikePattern = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_]+`)

// SanitizeGHDetail condenses multi-line gh output to a single
// "; "-joined line, dropping lines that carry credential material
// (token-scope listings, Authorization headers) and redacting
// token-shaped substrings, then truncating (the same 500-char cap the
// read client uses for GraphQL errors).
func SanitizeGHDetail(s string) string {
	parts := []string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "token scopes") ||
			strings.Contains(lower, "authorization:") ||
			strings.HasPrefix(lower, "scopes:") {
			continue
		}
		parts = append(parts, tokenLikePattern.ReplaceAllString(line, "[redacted-token]"))
	}
	return truncate(strings.Join(parts, "; "), 500)
}

// runGH runs one gh invocation and returns its stdout. On failure the
// error names the argv (which never contains a body — bodies travel by
// --body-file path only, SPEC section 11) and carries the sanitised
// stderr.
func (c *Client) runGH(ctx context.Context, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("gh %s: %w", strings.Join(args, " "), ctxErr)
		}
		label := "gh " + strings.Join(args, " ")
		if detail := SanitizeGHDetail(stderr.String()); detail != "" {
			return "", fmt.Errorf("%s: %w: %s", label, err, detail)
		}
		return "", fmt.Errorf("%s: %w", label, err)
	}
	return stdout.String(), nil
}

func validateRepoNumber(repo string, number int) error {
	if _, _, err := splitRepo(repo); err != nil {
		return err
	}
	if number <= 0 {
		return fmt.Errorf("invalid PR number %d for repo %s", number, repo)
	}
	return nil
}

func prNumberArg(number int) string { return fmt.Sprintf("%d", number) }

// OpenPR runs `gh pr view <n> --repo <r> --web` (SPEC section 11).
func (c *Client) OpenPR(ctx context.Context, repo string, number int) error {
	if err := validateRepoNumber(repo, number); err != nil {
		return err
	}
	_, err := c.runGH(ctx, "pr", "view", prNumberArg(number), "--repo", repo, "--web")
	return err
}

// DiffPR runs `gh pr diff <n> --repo <r>` and returns the raw patch
// (SPEC section 11; read-only).
func (c *Client) DiffPR(ctx context.Context, repo string, number int) (string, error) {
	if err := validateRepoNumber(repo, number); err != nil {
		return "", err
	}
	return c.runGH(ctx, "pr", "diff", prNumberArg(number), "--repo", repo)
}

// RequestReviewers re-requests review (SPEC section 11): one
// `gh api` POST per reviewer kind — users first, then teams — as the
// SPEC mechanism states ("One gh api POST per reviewer kind"). Both
// kinds in a single POST would also work against the REST endpoint,
// but per-kind POSTs keep each argv unambiguous (a team slug passed
// as a user login is a 422) and match the SPEC table exactly. When
// only one kind is present a single POST runs.
func (c *Client) RequestReviewers(ctx context.Context, repo string, number int, users, teams []string) error {
	if err := validateRepoNumber(repo, number); err != nil {
		return err
	}
	if len(users) == 0 && len(teams) == 0 {
		return fmt.Errorf("no reviewers to re-request for %s#%d", repo, number)
	}
	endpoint := fmt.Sprintf("repos/%s/pulls/%d/requested_reviewers", repo, number)
	if len(users) > 0 {
		args := []string{"api", endpoint, "-X", "POST"}
		for _, login := range users {
			args = append(args, "-f", "reviewers[]="+login)
		}
		if _, err := c.runGH(ctx, args...); err != nil {
			return err
		}
	}
	if len(teams) > 0 {
		args := []string{"api", endpoint, "-X", "POST"}
		for _, slug := range teams {
			args = append(args, "-f", "team_reviewers[]="+slug)
		}
		if _, err := c.runGH(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

// ApprovePR runs `gh pr review <n> --repo <r> --approve
// [--body-file <tmp>]` (SPEC section 11). bodyFile is a path the
// caller owns: this layer passes it through and never deletes it.
func (c *Client) ApprovePR(ctx context.Context, repo string, number int, bodyFile string) error {
	if err := validateRepoNumber(repo, number); err != nil {
		return err
	}
	args := []string{"pr", "review", prNumberArg(number), "--repo", repo, "--approve"}
	if bodyFile != "" {
		args = append(args, "--body-file", bodyFile)
	}
	_, err := c.runGH(ctx, args...)
	return err
}

// CommentPR runs `gh pr review <n> --repo <r> --comment --body-file
// <tmp>` (SPEC section 11). bodyFile is required and is a path the
// caller owns (never deleted here).
func (c *Client) CommentPR(ctx context.Context, repo string, number int, bodyFile string) error {
	if err := validateRepoNumber(repo, number); err != nil {
		return err
	}
	if bodyFile == "" {
		return fmt.Errorf("comment on %s#%d requires a body file", repo, number)
	}
	_, err := c.runGH(ctx, "pr", "review", prNumberArg(number), "--repo", repo, "--comment", "--body-file", bodyFile)
	return err
}

// ValidMergeMethod reports whether method is merge|squash|rebase.
func ValidMergeMethod(method string) bool {
	switch method {
	case "merge", "squash", "rebase":
		return true
	default:
		return false
	}
}

// MergePR runs `gh pr merge <n> --repo <r> --<method>
// [--delete-branch]` (SPEC section 11). Callers (core) own the SPEC
// section 12 preflight; this layer only executes.
func (c *Client) MergePR(ctx context.Context, repo string, number int, method string, deleteBranch bool) error {
	if err := validateRepoNumber(repo, number); err != nil {
		return err
	}
	if !ValidMergeMethod(method) {
		return fmt.Errorf("invalid merge method %q: want merge, squash, or rebase", method)
	}
	args := []string{"pr", "merge", prNumberArg(number), "--repo", repo, "--" + method}
	if deleteBranch {
		args = append(args, "--delete-branch")
	}
	_, err := c.runGH(ctx, args...)
	return err
}
