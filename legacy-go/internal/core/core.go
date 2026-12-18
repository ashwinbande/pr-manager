// Package core is the TUI/CLI parity core for manual tracking operations
// (SPEC sections 2, 4.1-4.2, 10.2, 10.3, 10.6; Task 6): every feature/PR
// mutation the CLI performs lives here as a function over internal/store,
// and the CLI in package main is a thin adapter (flag parsing, confirm
// prompts, envelope rendering). The future TUI (Tasks 12-13) must call
// these same functions (SPEC section 10.1 parity by construction).
//
// Placement decision (Task 6): core logic sits in internal/core, while
// CLI wiring stays in package main next to the existing config/doctor
// commands. That mirrors internal/config (logic) + config_cmd.go (CLI)
// from Task 2, and keeps poll (daemon-only orchestration, Task 5) out of
// the manual-write path: these functions never touch state.yaml. In
// particular pr move-feature preserves a PR's state.yaml snapshot for
// free, because snapshots are keyed by URL (SPEC section 4.2).
//
// All tracking.yaml mutations go through store Node edits
// (UpdateTracking / SaveTracking after reload): lockfile-serialised,
// atomic, and re-applied to fresh on-disk content if the owner
// hand-edited the file between our read and our write (SPEC section 4).
// config.yaml repo auto-append likewise edits the Node tree so owner
// comments survive (SPEC section 4.1).
package core

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// Error is a user-facing core failure carrying the SPEC section 10.5
// machine code and the exit code the CLI must use. Validation failures
// exit 2; confirmation failures exit 4 (confirmation_required, section
// 10.6). Store/parse errors are returned unwrapped-ish (wrapped with
// context) and the CLI maps them to exit 2.
type Error struct {
	Code     string
	Message  string
	Hint     string
	ExitCode int
}

func (e *Error) Error() string { return e.Message }

// ConfirmationRequiredCode is the SPEC section 10.6 machine code for
// confirm-gated operations attempted without confirmation.
const ConfirmationRequiredCode = "confirmation_required"

func usageError(code, message, hint string) *Error {
	return &Error{Code: code, Message: message, Hint: hint, ExitCode: 2}
}

func confirmationError(message, hint string) *Error {
	return &Error{Code: ConfirmationRequiredCode, Message: message, Hint: hint, ExitCode: 4}
}

// IsConfirmationRequired reports whether err is a confirmation_required
// failure (exit 4).
func IsConfirmationRequired(err error) bool {
	var ce *Error
	return errors.As(err, &ce) && ce.Code == ConfirmationRequiredCode
}

// Service runs tracking operations against one store. Now is injectable
// for tests; nil means time.Now. Timestamps are truncated to seconds
// (RFC3339 storage precision).
//
// GitHub and Signal are the Task 11 seams: GitHub is the write/read
// client for GitHub operations (nil = github.NewClient(), the real
// gh-backed client), Signal delivers a signal to a PID (nil =
// syscall.Kill). Tests inject fakes; the CLI/TUI use the defaults.
type Service struct {
	Store  *store.Store
	Now    func() time.Time
	GitHub GitHubOps
	Signal func(pid int, sig syscall.Signal) error
}

func NewService(s *store.Store) *Service { return &Service{Store: s} }

func (s *Service) now() time.Time {
	t := time.Now()
	if s != nil && s.Now != nil {
		t = s.Now()
	}
	return t.UTC().Truncate(time.Second)
}

func (s *Service) requireStore() error {
	if s == nil || s.Store == nil {
		return usageError("usage_error", "core: nil store", "")
	}
	return nil
}

// --- Views (JSON shapes; Task 7 locks the full read contract) -----------

// PR is the read view of one tracked PR entry (SPEC section 4.2).
type PR struct {
	URL            string                `json:"url"`
	Repo           string                `json:"repo"`
	Number         int                   `json:"number"`
	Stack          int                   `json:"stack"`
	Feature        string                `json:"feature"`
	SelfReviewedAt *time.Time            `json:"self_reviewed_at,omitempty"`
	TeamAskedAt    *time.Time            `json:"team_asked_at,omitempty"`
	SnoozedUntil   *time.Time            `json:"snoozed_until,omitempty"`
	Reminder       *store.ReminderConfig `json:"reminder,omitempty"`
}

// Feature is the read view of one feature (SPEC section 4.2). PRs is
// populated by ShowFeature/CreateFeature results and for archive
// results; ListFeatures leaves it empty (PRCount carries the size).
// Freshness is populated only by the `feature show` CLI adapter (via
// Service.Freshness, Task 7) so the read carries the same freshness
// block as pr list/show; it stays nil (omitted) elsewhere.
// Vars is the per-scope vars view (ticket A10, additive): populated
// by ShowFeature only when global or feature vars exist (same shape
// as pr show's vars field, feature depth: global/feature columns +
// sources), so var-free output is byte-identical to the pre-A10 shape.
// Hooks is the per-scope hooks view (ticket A10 review M3, additive):
// populated by ShowFeature only when global or feature hooks exist
// (list-hooks shape at feature depth), omitted otherwise.
type Feature struct {
	Name     string `json:"name"`
	Archived bool   `json:"archived"`
	OnMerged string `json:"on_merged"`
	// Icon/Color (issue #17 decorations): omitted when unset so
	// pre-#17 JSON output is unchanged.
	Icon     string                `json:"icon,omitempty"`
	Color    string                `json:"color,omitempty"`
	PRCount  int                   `json:"pr_count"`
	PRs      []PR                  `json:"prs,omitempty"`
	Reminder *store.ReminderConfig `json:"reminder,omitempty"`
	Vars     *VarsView             `json:"vars,omitempty"`
	Hooks    *HooksView            `json:"hooks,omitempty"`
	// Actions is the effective custom-actions view for the feature
	// row (issue #26, additive): present only when non-empty.
	Actions   *ActionsView `json:"actions,omitempty"`
	Freshness *Freshness   `json:"freshness,omitempty"`
}

// HookApplied reports one hook stored by a one-command
// add/create (issue #4). Index is the stored position in the
// target entry's event list.
type HookApplied struct {
	Scope string `json:"scope"` // feature|pr
	URL   string `json:"url,omitempty"`
	Event string `json:"event"`
	Index int    `json:"index"`
}

// ScheduleApplied reports one schedule stored by a one-command
// add/create (issue #4).
type ScheduleApplied struct {
	Scope string `json:"scope"` // feature|pr
	URL   string `json:"url,omitempty"`
	Name  string `json:"name"`
}

// FeatureResult is the outcome of a feature mutation.
type FeatureResult struct {
	Feature  Feature  `json:"feature"`
	Noop     bool     `json:"noop,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// VarsApplied lists the var keys stored by
	// CreateFeatureWithVars (ticket A8); omitted when none.
	VarsApplied []string `json:"vars_applied,omitempty"`
	// HooksApplied/SchedulesApplied report --hook/--schedule items
	// stored by the one-command paths (issue #4); omitted when none.
	HooksApplied     []HookApplied     `json:"hooks_applied,omitempty"`
	SchedulesApplied []ScheduleApplied `json:"schedules_applied,omitempty"`
	// DefaultsApplied reports the issue #11 defaults-template
	// copy per added PR URL; omitted when no copy ran.
	DefaultsApplied map[string]*DefaultsApplied `json:"defaults_applied,omitempty"`
}

// AddPRResult is the outcome of adding PRs to a feature.
type AddPRResult struct {
	Feature string `json:"feature"`
	Added   []PR   `json:"added"`
	// Noop means "no PR was added" (Added is empty) — it does NOT
	// mean "nothing changed": a same-feature vars add that stores
	// new or changed var values on already-tracked PRs reports
	// Noop=true alongside VarsApplied.
	Noop     bool     `json:"noop,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// VarsApplied maps each target PR URL (newly added, or already
	// tracked in this feature) to the var keys applied to it by
	// AddPRsWithVars (ticket A8); omitted when no vars were given.
	VarsApplied map[string][]string `json:"vars_applied,omitempty"`
	// HooksApplied/SchedulesApplied report --hook/--schedule items
	// stored by the one-command path (issue #4); omitted when none.
	HooksApplied     []HookApplied     `json:"hooks_applied,omitempty"`
	SchedulesApplied []ScheduleApplied `json:"schedules_applied,omitempty"`
	// DefaultsApplied reports the issue #11 defaults-template
	// copy per target URL (new or noop-added); omitted when no
	// copy ran. A noop-add (already tracked, nothing added) is
	// reported Noop=true alongside it.
	DefaultsApplied map[string]*DefaultsApplied `json:"defaults_applied,omitempty"`
}

// PRResult is the outcome of a single-PR mutation.
type PRResult struct {
	PR       PR       `json:"pr"`
	Noop     bool     `json:"noop,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// MovePRResult is the outcome of pr move-feature.
type MovePRResult struct {
	PR          PR       `json:"pr"`
	FromFeature string   `json:"from_feature"`
	ToFeature   string   `json:"to_feature"`
	Noop        bool     `json:"noop,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}

// StackResult is the outcome of pr stack: the PR plus its whole
// feature+repo group in stack order.
type StackResult struct {
	PR       PR       `json:"pr"`
	Feature  string   `json:"feature"`
	Repo     string   `json:"repo"`
	Stack    []PR     `json:"stack"`
	Noop     bool     `json:"noop,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

func prView(feature string, tracked store.TrackedPR) PR {
	repo, number, _, err := ParsePRURL(tracked.URL)
	if err != nil {
		repo, number = "", 0
	}
	return PR{
		URL:            tracked.URL,
		Repo:           repo,
		Number:         number,
		Stack:          tracked.Stack,
		Feature:        feature,
		SelfReviewedAt: tracked.SelfReviewedAt,
		TeamAskedAt:    tracked.TeamAskedAt,
		SnoozedUntil:   tracked.SnoozedUntil,
		Reminder:       tracked.Reminder,
	}
}

func featureView(f store.TrackingFeature, includePRs bool) Feature {
	view := Feature{
		Name:     f.Name,
		Archived: f.Archived,
		OnMerged: store.EffectiveOnMerged(f.OnMerged),
		Icon:     strings.TrimSpace(f.Icon),
		Color:    f.Color,
		PRCount:  len(f.PRs),
		Reminder: f.Reminder,
	}
	if includePRs {
		view.PRs = make([]PR, 0, len(f.PRs))
		for _, tracked := range f.PRs {
			view.PRs = append(view.PRs, prView(f.Name, tracked))
		}
		if len(view.PRs) == 0 {
			view.PRs = []PR{}
		}
	}
	return view
}

// --- PR URL parsing -------------------------------------------------------

// ParsePRURL parses and canonicalises a tracked PR URL
// (https://github.com/<owner>/<repo>/pull/<number>, SPEC sections 4.1,
// 5). Anything else — other hosts (github.com-only in v1), other
// schemes, query/fragment, extra path segments, non-positive numbers —
// is an error. The canonical form rebuilds the URL from its parts, so
// inputs like a leading-zero number normalise to one identity.
func ParsePRURL(raw string) (repo string, number int, canonical string, err error) {
	trimmed := strings.TrimSpace(raw)
	u, perr := url.Parse(trimmed)
	if perr != nil {
		return "", 0, "", fmt.Errorf("invalid PR URL %q: %v", raw, perr)
	}
	if !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Host, "github.com") ||
		u.User != nil || u.Port() != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", 0, "", fmt.Errorf("invalid PR URL %q: want https://github.com/<owner>/<repo>/pull/<number> (github.com only)", raw)
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return "", 0, "", fmt.Errorf("invalid PR URL %q: want https://github.com/<owner>/<repo>/pull/<number>", raw)
	}
	if !validRepoSegment(parts[0]) || !validRepoSegment(parts[1]) {
		return "", 0, "", fmt.Errorf("invalid PR URL %q: owner and repo names may only contain letters, digits, '.', '_' and '-'", raw)
	}
	n, convErr := strconv.Atoi(parts[3])
	if convErr != nil || n <= 0 {
		return "", 0, "", fmt.Errorf("invalid PR URL %q: %q is not a positive PR number", raw, parts[3])
	}
	repo = parts[0] + "/" + parts[1]
	canonical = fmt.Sprintf("https://github.com/%s/pull/%d", repo, n)
	return repo, n, canonical, nil
}

// ValidRepoName reports whether name is a valid github.com
// <owner>/<repo> config repo name (SPEC section 4.1), matching the
// config validator's rules.
func ValidRepoName(name string) bool {
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return false
	}
	return validRepoSegment(parts[0]) && validRepoSegment(parts[1])
}

func validRepoSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// --- Snooze duration parsing ---------------------------------------------

// ParseDuration parses a snooze duration (SPEC section 10.2): one or
// more <positive integer><unit> groups with units w (weeks), d (days),
// h (hours) and m (minutes), e.g. 30m, 24h, 2d, 1w, 1h30m. Bare numbers,
// unknown units (including seconds), fractions, duplicates of a unit
// and zero totals are rejected.
func ParseDuration(s string) (time.Duration, error) {
	orig := s
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("invalid duration %q: want e.g. 30m, 24h, 2d, 1w or 1h30m", orig)
	}
	units := map[byte]time.Duration{
		'w': 7 * 24 * time.Hour,
		'd': 24 * time.Hour,
		'h': time.Hour,
		'm': time.Minute,
	}
	seen := map[byte]bool{}
	var total time.Duration
	for len(s) > 0 {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 {
			return 0, fmt.Errorf("invalid duration %q: want e.g. 30m, 24h, 2d, 1w or 1h30m", orig)
		}
		n, err := strconv.ParseInt(s[:i], 10, 64)
		if err != nil || n <= 0 || n > 1_000_000 {
			return 0, fmt.Errorf("invalid duration %q: %q is not a positive amount", orig, s[:i])
		}
		if i >= len(s) {
			return 0, fmt.Errorf("invalid duration %q: missing unit after %q (w, d, h or m)", orig, s[:i])
		}
		unit, ok := units[s[i]]
		if !ok {
			return 0, fmt.Errorf("invalid duration %q: unknown unit %q (want w, d, h or m)", orig, string(s[i]))
		}
		if seen[s[i]] {
			return 0, fmt.Errorf("invalid duration %q: unit %q given more than once", orig, string(s[i]))
		}
		seen[s[i]] = true
		total += time.Duration(n) * unit
		if total <= 0 { // overflow guard (n capped above, but stay safe)
			return 0, fmt.Errorf("invalid duration %q: duration too large", orig)
		}
		s = s[i+1:]
	}
	if total <= 0 {
		return 0, fmt.Errorf("invalid duration %q: duration must be positive", orig)
	}
	return total, nil
}

// --- Tracking loading / updating ------------------------------------------

// loadTrackingDecoded reads tracking.yaml's decoded view. A missing
// file is an empty version-1 tracking (a fresh config dir has no
// features yet) — notably it does NOT create the file; writes do.
func (s *Service) loadTrackingDecoded() (store.Tracking, error) {
	f, err := s.Store.LoadTracking()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Tracking{TrackingVersion: 1, Features: []store.TrackingFeature{}}, nil
		}
		return store.Tracking{}, err
	}
	return store.DecodeTracking(f)
}

// decodeTrackingDoc decodes a fresh document node (inside an
// UpdateTracking mutation) into the read view, with the same version
// guard as store.DecodeTracking.
func decodeTrackingDoc(doc *yaml.Node) (store.Tracking, error) {
	var tr store.Tracking
	if err := doc.Decode(&tr); err != nil {
		return store.Tracking{}, usageError("tracking_invalid", fmt.Sprintf("tracking.yaml: %v", err), "Fix the YAML in tracking.yaml; nothing was written")
	}
	if tr.TrackingVersion > 1 {
		return store.Tracking{}, usageError("tracking_invalid", fmt.Sprintf("tracking.yaml: tracking_version is %d, but this build supports version 1", tr.TrackingVersion), "Fix the YAML in tracking.yaml; nothing was written")
	}
	if tr.Features == nil {
		tr.Features = []store.TrackingFeature{}
	}
	return tr, nil
}

// updateTracking applies mutate to the freshest tracking.yaml content
// (reload-and-reapply under the lockfile, SPEC section 4), creating
// the file from an empty document when it does not exist yet.
func (s *Service) updateTracking(mutate func(doc *yaml.Node) error) error {
	loaded, err := s.Store.LoadTracking()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			nf := store.NewNodeFile(s.Store.TrackingPath())
			if err := mutate(nf.Doc()); err != nil {
				return err
			}
			return s.Store.SaveTracking(nf)
		}
		return err
	}
	return s.Store.UpdateTracking(loaded, mutate)
}

func findFeatureDecoded(tr store.Tracking, name string) (store.TrackingFeature, int, bool) {
	for i, f := range tr.Features {
		if f.Name == name {
			return f, i, true
		}
	}
	return store.TrackingFeature{}, -1, false
}

func featureNames(tr store.Tracking) []string {
	names := make([]string, 0, len(tr.Features))
	for _, f := range tr.Features {
		names = append(names, f.Name)
	}
	return names
}

func featureNotFoundError(name string, tr store.Tracking) *Error {
	msg := fmt.Sprintf("feature %q not found", name)
	if names := featureNames(tr); len(names) > 0 {
		msg += fmt.Sprintf("; known features: %s", strings.Join(names, ", "))
	} else {
		msg += "; no features are tracked yet"
	}
	return usageError("feature_not_found", msg, "Create it with 'pr-manager feature create <name>' or pick a name from 'pr-manager feature list'")
}

// findOwnerFeature returns the name of the feature tracking url
// (canonicalised tracked URLs compare canonically), or "".
func findOwnerFeature(tr store.Tracking, canonicalURL string) string {
	for _, f := range tr.Features {
		for _, pr := range f.PRs {
			if _, _, canon, err := ParsePRURL(pr.URL); err == nil {
				if canon == canonicalURL {
					return f.Name
				}
			} else if pr.URL == canonicalURL {
				return f.Name
			}
		}
	}
	return ""
}

// validateAddURLs canonicalises and cross-checks a URL set for an
// atomic add: every URL must parse, no repeats within the set, and no
// URL may already be tracked anywhere. It returns canonical URLs and
// their repos in input order. On any failure nothing is returned and
// (callers guarantee) nothing is written.
func validateAddURLs(tr store.Tracking, rawURLs []string) (canonicals []string, repos []string, err error) {
	if len(rawURLs) == 0 {
		return nil, nil, usageError("usage_error", "no PR URLs given", "Pass at least one PR URL")
	}
	seen := map[string]bool{}
	for _, raw := range rawURLs {
		repo, _, canonical, perr := ParsePRURL(raw)
		if perr != nil {
			return nil, nil, usageError("invalid_pr_url", perr.Error(), "URLs must look like https://github.com/<owner>/<repo>/pull/<number>")
		}
		if seen[canonical] {
			return nil, nil, usageError("invalid_pr_url", fmt.Sprintf("PR URL %s given more than once", canonical), "Pass each URL once; the add is atomic so nothing was added")
		}
		seen[canonical] = true
		if owner := findOwnerFeature(tr, canonical); owner != "" {
			return nil, nil, usageError("duplicate_pr_url",
				fmt.Sprintf("PR URL %s is already tracked in feature %q", canonical, owner),
				"A PR lives in exactly one feature; untrack it there or move it with 'pr-manager pr move-feature'")
		}
		canonicals = append(canonicals, canonical)
		repos = append(repos, repo)
	}
	return canonicals, repos, nil
}
