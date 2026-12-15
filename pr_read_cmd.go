package main

import (
	"fmt"
	"strings"
	"time"

	"pr-manager/internal/core"
)

// `pr-manager pr list` / `pr-manager pr show` (SPEC sections 7.1, 7.4, 9.1,
// 9.3, 10.2, 10.5; Task 7). Reads come only from tracking.yaml +
// state.yaml via internal/core — no GitHub calls here. Text mode is
// the TUI tree information content in plain text (never colour when
// piped; this CLI never emits colour at all). --json returns the
// locked schema_version 1 shapes from internal/core/read.go.
//
// Freshness: output always carries the freshness block. Without
// --require-fresh, stale data still exits 0; with it, stale exits 5
// after printing the (labelled) output (SPEC section 10.5).

func (c *cli) cmdPRList(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr list [--feature <name>] [--repo <owner/repo>] [--status <derived-status>] [--open-only] [--require-fresh] [--config-dir <path>] [--json]\n\nList tracked PRs as a Feature > Repo > PR tree (archived features excluded). --status takes a derived status (see SPEC section 7.1, plus \"unknown\" for never-polled PRs). --require-fresh exits 5 when daemon state is stale.\n")
		return 0
	}
	openOnly := false
	requireFresh := false
	positional, values, err := parseCmdFlags(args,
		map[string]bool{"feature": false, "repo": false, "status": false},
		map[string]*bool{"open-only": &openOnly, "require-fresh": &requireFresh})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr list: %v", err), "Run 'pr-manager pr list --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr list: unexpected argument %q", positional[0]), "Run 'pr-manager pr list --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListPRs(core.PRListFilter{
		Feature:  singleValue(values, "feature"),
		Repo:     singleValue(values, "repo"),
		Status:   singleValue(values, "status"),
		OpenOnly: openOnly,
	})
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
	} else {
		for _, line := range c.renderPRListText(view) {
			fmt.Fprintln(c.stdout, line)
		}
	}
	if requireFresh && view.Freshness.Stale {
		c.printStaleHint()
		return 5
	}
	return 0
}

const staleHintText = "daemon state is stale; run 'pr-manager daemon status' (and 'pr-manager doctor' if needed) — do not present this data as current"

// printStaleHint names the concrete next command for exit-5 stale reads
// (Task 16 error-hint audit). It goes to stderr so stdout JSON stays
// parseable; the exit code and labelled output are unchanged. In
// --json mode stderr carries the standard error envelope (code
// stale_state); in text mode it stays the plain `hint: ...` line.
func (c *cli) printStaleHint() {
	if c.opts.json {
		writeJSON(c.stderr, errorEnvelope{
			SchemaVersion: 1,
			OK:            false,
			Error:         errorBody{Code: "stale_state", Message: "daemon state is stale", Hint: staleHintText},
		})
		return
	}
	fmt.Fprintf(c.stderr, "hint: %s\n", staleHintText)
}

func (c *cli) cmdPRShow(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr show <PRREF> [--repo <owner/repo>] [--require-fresh] [--config-dir <path>] [--json]\n\nShow one tracked PR: tracking entry, latest snapshot, derived status and its inputs, stack neighbours, manual flags.\n")
		return 0
	}
	requireFresh := false
	positional, values, err := parseCmdFlags(args,
		map[string]bool{"repo": false},
		map[string]*bool{"require-fresh": &requireFresh})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr show: %v", err), "Run 'pr-manager pr show --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr show: exactly one PRREF is required", "Run 'pr-manager pr show --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ShowPR(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
	} else {
		for _, line := range c.renderPRShowText(view) {
			fmt.Fprintln(c.stdout, line)
		}
	}
	if requireFresh && view.Freshness.Stale {
		c.printStaleHint()
		return 5
	}
	return 0
}

// --- Text rendering -----------------------------------------------------------

// statusBadge returns the long CLI label. Short TUI twin:
// internal/tui statusBadge (8-char width contract).
func statusBadge(status string) string {
	switch status {
	case "merged":
		return "MERGED"
	case "closed":
		return "CLOSED"
	case "draft":
		return "DRAFT"
	case "conflict":
		return "CONFLICT"
	case "ci_failed":
		return "CI FAIL"
	case "changes_requested":
		return "CHANGES REQ"
	case "ci_pending":
		return "CI PENDING"
	case "ready_to_merge":
		return "READY"
	case "approved":
		return "APPROVED"
	case "awaiting_review":
		return "AWAITING REVIEW"
	case "pending_team_ask":
		return "PENDING TEAM ASK"
	case "self_review":
		return "SELF-REVIEW"
	case core.StatusUnknown:
		return "NO-SNAPSHOT"
	default:
		return strings.ToUpper(status)
	}
}

func formatAge(now, t time.Time) string {
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
}

func displayTitle(title string, snapshotPresent bool) string {
	if !snapshotPresent {
		return "(no snapshot)"
	}
	if title == "" {
		return "(no title)"
	}
	return title
}

func formatTS(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// statusSummary renders "{n} {status} · ..." in precedence order over
// the counts present (unknown last). Empty when no PRs.
func statusSummary(counts map[string]int) string {
	parts := []string{}
	for _, s := range core.ValidDerivedStatuses() {
		if n := counts[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, s))
		}
	}
	for s, n := range counts { // any future additive status, sorted deterministically below
		known := false
		for _, v := range core.ValidDerivedStatuses() {
			if v == s {
				known = true
				break
			}
		}
		if !known && n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, s))
		}
	}
	return strings.Join(parts, " · ")
}

// freshnessBanner returns the SPEC section 9.3 stale banner line, or
// "" when fresh.
func freshnessBanner(f core.Freshness) string {
	if !f.Stale {
		return ""
	}
	last := "never"
	if f.GeneratedAt != nil {
		last = f.GeneratedAt.UTC().Format(time.RFC3339)
	}
	reason := ""
	switch {
	case f.PollError != "":
		reason = "gh error: " + f.PollError
	case f.GeneratedAt == nil:
		reason = "no successful poll yet"
	default:
		reason = fmt.Sprintf("older than 3x poll interval (%ds)", 3*f.PollIntervalSeconds)
	}
	return fmt.Sprintf("⚠ daemon stale — last poll %s (%s)", last, reason)
}

// freshnessLine is the always-printed freshness footer for reads.
func freshnessLine(f core.Freshness) string {
	gen := "never"
	if f.GeneratedAt != nil {
		gen = f.GeneratedAt.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("freshness: generated_at=%s poll_interval_seconds=%d stale=%v poll_error=%q",
		gen, f.PollIntervalSeconds, f.Stale, f.PollError)
}

func (c *cli) renderPRListText(view core.PRListView) []string {
	now := c.nowTime()
	lines := []string{}
	if banner := freshnessBanner(view.Freshness); banner != "" {
		lines = append(lines, banner)
	}
	if len(view.Features) == 0 {
		lines = append(lines, "(no PRs)")
	}
	for _, f := range view.Features {
		switch {
		case f.Done:
			lines = append(lines, fmt.Sprintf("%s ✓ Done — %d/%d merged", f.Name, f.MergedCount, f.PRCount))
		case f.PRCount == 0:
			lines = append(lines, fmt.Sprintf("%s (no PRs)", f.Name))
		default:
			lines = append(lines, fmt.Sprintf("%s [%s] (%d/%d merged)", f.Name, statusSummary(f.StatusCounts), f.MergedCount, f.PRCount))
		}
		for _, r := range f.Repos {
			lines = append(lines, fmt.Sprintf("  %s [%s]", r.Repo, statusSummary(r.StatusCounts)))
			for _, pr := range r.PRs {
				lines = append(lines, prListLine(now, pr))
			}
		}
	}
	lines = append(lines, freshnessLine(view.Freshness))
	return lines
}

func prListLine(now time.Time, pr core.PRListEntry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "    #%d %s [%s]", pr.Number, displayTitle(pr.Title, pr.SnapshotPresent), statusBadge(pr.Status))
	if pr.SnapshotPresent {
		fmt.Fprintf(&b, " ci=%s", pr.CICategory)
	}
	if pr.UnresolvedCount > 0 {
		fmt.Fprintf(&b, " ⚠%d threads", pr.UnresolvedCount)
	}
	fmt.Fprintf(&b, " stack %d/%d", pr.Stack, pr.StackTotal)
	if pr.BlockedBy > 0 {
		fmt.Fprintf(&b, " blocked-by #%d", pr.BlockedBy)
	}
	if pr.Snoozed && pr.SnoozedUntil != nil {
		fmt.Fprintf(&b, " snoozed until %s", formatTS(pr.SnoozedUntil))
	}
	if pr.SelfReviewedAt != nil {
		b.WriteString(" self-reviewed")
	}
	if pr.TeamAskedAt != nil {
		fmt.Fprintf(&b, " team-asked %s", formatAge(now, *pr.TeamAskedAt))
	}
	if pr.WaitingSince != nil {
		fmt.Fprintf(&b, " waiting %s", formatAge(now, *pr.WaitingSince))
	}
	if !pr.SnapshotPresent {
		b.WriteString(" no-snapshot")
	}
	return b.String()
}

func (c *cli) renderPRShowText(v core.PRShowView) []string {
	lines := []string{}
	if banner := freshnessBanner(v.Freshness); banner != "" {
		lines = append(lines, banner)
	}
	lines = append(lines, fmt.Sprintf("#%d %s [%s]", v.Number, displayTitle(v.Title, v.SnapshotPresent), statusBadge(v.Status)))
	lines = append(lines, fmt.Sprintf("url: %s", v.URL))
	lines = append(lines, fmt.Sprintf("repo: %s", v.Repo))
	lines = append(lines, fmt.Sprintf("feature: %s", v.Feature))
	lines = append(lines, fmt.Sprintf("status: %s", v.Status))
	if v.SnapshotPresent {
		lines = append(lines, "snapshot: present")
	} else {
		lines = append(lines, "snapshot: none (no snapshot — never polled)")
	}
	lines = append(lines, fmt.Sprintf("stack: %d/%d", v.Stack, v.StackTotal))
	lines = append(lines, fmt.Sprintf("self_reviewed_at: %s", formatTS(v.SelfReviewedAt)))
	lines = append(lines, fmt.Sprintf("team_asked_at: %s", formatTS(v.TeamAskedAt)))
	lines = append(lines, fmt.Sprintf("snoozed_until: %s", formatTS(v.SnoozedUntil)))
	lines = append(lines, fmt.Sprintf("snoozed: %v", v.Snoozed))
	lines = append(lines, fmt.Sprintf("waiting_since: %s", formatTS(v.WaitingSince)))
	if v.Reminder != nil {
		lines = append(lines, fmt.Sprintf("reminder: timeout_hours=%d repeat_hours=%d", v.Reminder.TimeoutHours, v.Reminder.RepeatHours))
	}
	if v.Vars != nil && len(v.Vars.EffectivePR) > 0 {
		lines = append(lines, "vars (effective G+F+P):")
		for _, k := range sortedAnyKeys(v.Vars.EffectivePR) {
			line := fmt.Sprintf("  %s=%s", k, formatVarValue(v.Vars.EffectivePR[k]))
			if src := v.Vars.Sources[k]; src != "" {
				line += fmt.Sprintf(" [%s]", src)
			}
			lines = append(lines, line)
		}
	}
	lines = append(lines, formatHooksViewLines(v.Hooks)...)

	if v.Snapshot != nil {
		s := v.Snapshot
		lines = append(lines, "snapshot:")
		lines = append(lines, fmt.Sprintf("  state: %s", dashIfEmpty(s.State)))
		lines = append(lines, fmt.Sprintf("  draft: %v", s.IsDraft))
		lines = append(lines, fmt.Sprintf("  mergeable: %s", dashIfEmpty(s.Mergeable)))
		lines = append(lines, fmt.Sprintf("  review_decision: %s", dashIfEmpty(s.ReviewDecision)))
		lines = append(lines, fmt.Sprintf("  updated_at: %s", formatTS(s.UpdatedAt)))
		lines = append(lines, fmt.Sprintf("  head_ref: %s (%s)", dashIfEmpty(s.HeadRefName), dashIfEmpty(s.HeadRefOid)))
		lines = append(lines, fmt.Sprintf("  base_ref: %s (%s)", dashIfEmpty(s.BaseRefName), dashIfEmpty(s.BaseRefOid)))
		lines = append(lines, fmt.Sprintf("  additions: %d deletions: %d changed_files: %d", s.Additions, s.Deletions, s.ChangedFiles))
		lines = append(lines, fmt.Sprintf("  ci_category: %s", s.CICategory))
		lines = append(lines, fmt.Sprintf("  failing_checks: %s", joinOrDash(s.FailingChecks)))
		if len(s.Checks) == 0 {
			lines = append(lines, "  checks: (none)")
		} else {
			lines = append(lines, "  checks:")
			for _, ch := range s.Checks {
				lines = append(lines, fmt.Sprintf("    - %s: %s", ch.Name, ch.Category))
			}
		}
		if len(s.LatestReviews) == 0 {
			lines = append(lines, "  latest_reviews: (none)")
		} else {
			lines = append(lines, "  latest_reviews:")
			for _, r := range s.LatestReviews {
				author := r.AuthorLogin
				if author == "" {
					author = "(deleted user)"
				}
				line := fmt.Sprintf("    - %s %s", author, r.State)
				if r.SubmittedAt != nil {
					line += " " + formatTS(r.SubmittedAt)
				}
				if r.ChangesRequested {
					line += " [changes requested]"
				}
				lines = append(lines, line)
			}
		}
		if len(s.ReviewRequests) == 0 {
			lines = append(lines, "  review_requests: (none)")
		} else {
			lines = append(lines, "  review_requests:")
			for _, req := range s.ReviewRequests {
				lines = append(lines, "    - "+reviewRequestLabel(req))
			}
		}
		lines = append(lines, fmt.Sprintf("  unresolved_count: %d", s.UnresolvedCount))
	}

	d := v.Derivation
	lines = append(lines, "derivation:")
	lines = append(lines, fmt.Sprintf("  status: %s", d.Status))
	lines = append(lines, fmt.Sprintf("  ci_category: %s", d.CICategory))
	lines = append(lines, fmt.Sprintf("  require_ci: %v", d.RequireCI))
	lines = append(lines, fmt.Sprintf("  review_decision: %s", dashIfEmpty(d.ReviewDecision)))
	lines = append(lines, fmt.Sprintf("  approved: %v", d.Approved))
	lines = append(lines, fmt.Sprintf("  effective_changes_requested: %v", d.EffectiveChangesRequested))
	lines = append(lines, fmt.Sprintf("  changes_requested_bypassed: %v", d.ChangesRequestedBypassed))
	lines = append(lines, fmt.Sprintf("  cr_reviewers: %s", joinOrDash(d.CRReviewers)))
	lines = append(lines, fmt.Sprintf("  persisted_cr_reviewers: %s", joinOrDash(d.PersistedCRReviewers)))
	lines = append(lines, fmt.Sprintf("  ready: %v", d.Ready))
	lines = append(lines, fmt.Sprintf("  conflicting: %v", d.Conflicting))
	lines = append(lines, fmt.Sprintf("  review_request_count: %d", d.ReviewRequestCount))
	lines = append(lines, fmt.Sprintf("  stack_blocked: %v", d.StackBlocked))
	if d.BlockedBy > 0 {
		lines = append(lines, fmt.Sprintf("  blocked_by: #%d", d.BlockedBy))
	} else {
		lines = append(lines, "  blocked_by: -")
	}
	lines = append(lines, fmt.Sprintf("  blocking_prs: %s", joinIntsOrDash(d.BlockingPRs)))
	lines = append(lines, fmt.Sprintf("  failing_checks: %s", joinOrDash(d.FailingChecks)))

	lines = append(lines, "stack_neighbors:")
	lines = append(lines, "  lower: "+neighborLabel(v.StackNeighbors.Lower))
	lines = append(lines, "  higher: "+neighborLabel(v.StackNeighbors.Higher))

	lines = append(lines, freshnessLine(v.Freshness))
	return lines
}

func reviewRequestLabel(req core.ReviewRequestView) string {
	kind := strings.ToLower(req.Kind)
	name := req.Login
	if req.Slug != "" {
		name = req.Slug
	}
	if name == "" {
		return kind
	}
	return kind + " " + name
}

func neighborLabel(n *core.StackNeighbor) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("#%d %s (stack %d) [%s]", n.Number, displayTitle(n.Title, n.Status != core.StatusUnknown), n.Stack, statusBadge(n.Status))
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func joinOrDash(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ", ")
}

func joinIntsOrDash(items []int) string {
	if len(items) == 0 {
		return "-"
	}
	parts := make([]string, len(items))
	for i, n := range items {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}
