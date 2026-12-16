package tui

import (
	"context"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/glamour"
	"os"
	"pr-manager/internal/core"
	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
	"time"
)

// Reader is the core surface the TUI depends on (Task 13: the Task 12
// reads plus every write/read op the action overlays call).
// *core.Service implements it; tests inject recording fakes through
// the real service's GitHubOps seam instead, so stub call logs prove
// what the TUI asked core (and core asked gh) to do.
type Reader interface {
	ListPRs(core.PRListFilter) (core.PRListView, error)
	ShowPR(core.PRRef) (core.PRShowView, error)
	DiffPR(context.Context, core.PRRef) (core.DiffResult, error)
	OpenPR(context.Context, core.PRRef) (core.OpenResult, error)
	ReRequestReview(context.Context, core.PRRef) (core.ReRequestResult, error)
	ApprovePR(context.Context, core.PRRef, core.BodyInput) (core.ReviewResult, error)
	CommentPR(context.Context, core.PRRef, core.BodyInput) (core.ReviewResult, error)
	ListPRComments(context.Context, core.PRRef) (core.CommentsView, error)
	PostTopLevelComment(context.Context, core.PRRef, core.BodyInput) (core.ReviewResult, error)
	ReplyToThread(context.Context, core.PRRef, string, core.BodyInput) (core.ReplyResult, error)
	MergePreflight(context.Context, core.PRRef) (core.MergePreflightView, error)
	MergePR(context.Context, core.PRRef, core.MergeOptions) (core.MergeResult, error)
	MarkSelfReviewed(core.PRRef, bool) (core.PRResult, error)
	MarkTeamAsked(core.PRRef) (core.PRResult, error)
	SnoozeFor(core.PRRef, time.Duration) (core.PRResult, error)
	Unsnooze(core.PRRef) (core.PRResult, error)
	SetStack(core.PRRef, int) (core.StackResult, error)
	UntrackPR(core.PRRef, bool) (core.PRResult, error)
	ArchiveFeature(string, bool) (core.FeatureResult, error)
	MoveFeature(string, int) (core.FeatureResult, error)
	UnarchiveFeature(string) (core.FeatureResult, error)
	MovePR(core.PRRef, string) (core.MovePRResult, error)
	CreateFeature(string, []string) (core.FeatureResult, error)
	AddPRs(string, []string) (core.AddPRResult, error)
	ListFeatures(bool) ([]core.Feature, error)
	DaemonStatus() (core.DaemonStatusView, error)
	PollDaemon() (int, error)
	ActionLogTail(string, int) ([]hooks.LogEntry, error)
	LoadKeybindings() (map[string]string, error)
	HookContextForTest(core.PRRef, string) (core.HookTestContext, error)
	RunKeybinding(context.Context, string, engine.EventContext) (hooks.CommandResult, error)
	ListPRActions(core.PRRef) (core.ActionsView, error)
	ListFeatureActions(string) (core.ActionsView, error)
	PrepareActionRunForPR(core.PRRef, string) (core.PreparedActionRun, error)
	PrepareActionRunForFeature(string, string) (core.PreparedActionRun, error)
	RunPreparedAction(core.PreparedActionRun, bool) (core.ActionRunReceipt, error)
	NotificationHistory() (core.NotificationHistoryView, error)
	OpenPRByURL(context.Context, string) (core.OpenResult, error)
}

// Options carries model construction knobs (tests override the
// poll interval and clock; production uses the defaults).
type Options struct {
	PollInterval time.Duration
	Now          func() time.Time
}

const defaultPollInterval = 500 * time.Millisecond

// fileSig is a cheap stat fingerprint (mtime + size + existence)
// used by the freshness watch: the ticker stats the watched files
// and only a changed signature triggers a core reload.
type fileSig struct {
	mod    time.Time
	size   int64
	exists bool
}

func sigOf(path string) fileSig {
	info, err := os.Stat(path)
	if err != nil {
		return fileSig{}
	}
	return fileSig{mod: info.ModTime(), size: info.Size(), exists: true}
}

func (s fileSig) equal(o fileSig) bool {
	return s.exists == o.exists && s.size == o.size && s.mod.Equal(o.mod)
}

// --- Messages ------------------------------------------------------------

type tickMsg time.Time

// marqueeMsg drives the selected-row marquee (see stepMarquee in
// tree.go). The chain runs only while the selected row has an
// overflowing TITLE/REVIEWERS cell; the poll tickMsg starts it.
type marqueeMsg time.Time

const marqueeInterval = 150 * time.Millisecond

// marqueeDwellTicks is the pause at each end of the scroll, in
// marquee ticks (~1s at marqueeInterval).
const marqueeDwellTicks = 7

type listLoadedMsg struct {
	view            core.PRListView
	err             error
	trackingChanged bool
}

type detailLoadedMsg struct {
	url  string
	seq  int
	view core.PRShowView
	err  error
}

type diffLoadedMsg struct {
	url    string
	result core.DiffResult
	err    error
}

type commentsLoadedMsg struct {
	url  string
	seq  int
	view core.CommentsView
	err  error
}

// commentsSentMsg reports a drawer send (top-level or reply) outcome.
type commentsSentMsg struct {
	err error
}

// Model is the BubbleTea model. It is used by value (the BubbleTea
// convention); maps/slices are rebuilt rather than mutated in
// place where sharing would be unsafe.
type Model struct {
	svc          Reader
	store        *store.Store
	pollInterval time.Duration
	nowFn        func() time.Time

	width  int
	height int

	view      core.PRListView
	loaded    bool
	loadErr   string
	rows      []row
	cursor    int
	offset    int
	collapsed map[collapseKey]bool
	ui        *store.UI

	detailOpen    bool
	detail        *core.PRShowView
	detailURL     string
	detailSeq     int
	detailErr     string
	detailVP      viewport.Model
	detailYOffset int

	diffOpen    bool
	diffURL     string
	diffResult  core.DiffResult
	diffErr     string
	diffLoading bool
	diffVP      viewport.Model

	// Comments drawer (c): chat timeline + pinned bottom composer.
	commentsOpen    bool
	commentsURL     string
	commentsSeq     int
	commentsView    *core.CommentsView
	commentsErr     string
	commentsLoading bool
	commentsVP      viewport.Model
	commentsStarts  []int // first rendered line per timeline item
	commentsSel     int   // selected timeline item (scroll mode)
	commentsTyping  bool  // true = keys go to bottom box; false = scroll mode
	commentsText    textBuffer
	commentsBoxErr  string
	replyThreadID   string
	replyLabel      string

	commentsRenderCache map[string][]string
	commentsGlCache     map[int]*glamour.TermRenderer

	notice      string
	noticeTicks int
	// noticeError: sticky error notice — warn-styled, never
	// tick-expired, never clobbered by a reload notice; any
	// keypress dismisses it (see setErrorNotice).
	noticeError bool

	// Selected-row marquee state (tree.go stepMarquee). marqueeFor
	// is the PR number the offset belongs to; 0 = none.
	marqueeOffset  int
	marqueeHold    int
	marqueeFor     int
	marqueeRunning bool

	// Task 13 overlay state (single modal at a time; see actions.go).
	// All of it lives in the Model so a tracking.yaml reload
	// (listLoadedMsg) preserves in-progress composer/prompt text
	// (SPEC 9.3).
	overlay overlayKind

	composerKind string // "approve" | "comment"
	composerURL  string
	composerText textBuffer
	composerErr  string

	promptKind string // "new-feature-name"
	promptText textBuffer
	promptErr  string

	multiKind          string // "new-feature-urls" | "add-urls"
	multiText          textBuffer
	multiErr           string
	pendingFeatureName string
	targetFeature      string

	snoozeURL    string
	snoozed      bool // captured at menu open (active snooze)
	snoozeCustom bool
	snoozeCursor int

	pickerItems  []string
	pickerCursor int
	pickerURL    string

	confirmKind    string // "untrack" | "archive" | "unarchive" | "rerequest" | "quit" | "custom-action"
	confirmURL     string
	confirmFeature string

	// Custom-actions menu (u, issue #26): effective actions for the
	// row the menu opened on, rendered payload for its confirm.
	customActions  []core.ActionListEntry
	customCursor   int
	customURL      string
	customFeature  string
	customName     string
	customRendered string
	// customPrepared is the exact snapshot the confirm overlay
	// showed; `y` enqueues it verbatim (no re-render).
	customPrepared    core.PreparedActionRun
	customPreparedSet bool

	mergeURL     string
	mergePF      *core.MergePreflightView
	mergeErr     string
	mergeLoading bool
	mergeStage   int // 0 = first confirm, 1 = stack-override confirm

	daemonStatus *core.DaemonStatusView
	daemonErr    string

	logEntries []hooks.LogEntry
	logURL     string
	logErr     string
	logOffset  int

	notifEntries []core.Notification
	notifDays    int
	notifErr     string
	notifCursor  int
	// Search state (issue #32): one sticky query per view, session
	// only. Focus is a text-entry state like a composer; leaving
	// the view's scope turns focus off but keeps the query.
	searchMain       string
	searchMainFocus  bool
	searchNotif      string
	searchNotifFocus bool
	notifSavedID     notifIdentity
	notifSavedHas    bool
	// Notification-pane marquee state (notifications.go
	// stepNotifMarquee); notifMarqueeFor is cursor+1, 0 = none.
	notifMarqueeOffset int
	notifMarqueeHold   int
	notifMarqueeFor    int

	helpOffset int

	keybindings    map[string]string
	keybindingsErr string

	stateSig    fileSig
	trackingSig fileSig
	configSig   fileSig
}
