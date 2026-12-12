package engine

import (
	"pr-manager/internal/store"
	"time"
)

// applyD17 runs one dimension through the D17 two-value rule
// (SPEC-HOOKS-V2 D17) against d17's stored EventValues and reports
// whether the event fires this poll:
//
//   - absent stored value: seed observed=fired=cur, fire nothing
//     (D15 seed-silently) — except a seedExempt dimension whose
//     condition holds (pr_added): seed the same way and fire, so
//     the first OPEN poll is not swallowed by its own seeding;
//   - otherwise fire iff cond && cur != stored fired;
//   - update: fired = cur if fired this poll, else fired = cur
//     silently when cond does not hold (exit reset); observed =
//     cur every poll.
//
// The setters are only called after the entry exists (seeded or
// previously stored), per the store helper contract.
func applyD17(d17 *store.StatePR, dim eventDimension) bool {
	name := string(dim.name)
	stored, ok := d17.GetEventValue(name)
	if !ok {
		d17.SeedEventValue(name, dim.cur)
		return dim.seedExempt && dim.cond
	}
	fire := dim.cond && dim.cur != stored.Fired
	if fire || !dim.cond {
		d17.SetEventFired(name, dim.cur)
	}
	d17.SetEventObserved(name, dim.cur)
	return fire
}

type reminderLifecycle struct {
	WaitingSince   *time.Time
	LastRemindedAt *time.Time
	Due            bool
}

// updateReminderLifecycle applies SPEC 7.3. See the package-level
// lifecycle notes on Detect for the precedence rules.
func updateReminderLifecycle(in DetectInput, after Derived, now time.Time) reminderLifecycle {
	curr := in.Current
	clearClock := after.Approved || after.EffectiveChangesRequested ||
		curr.IsDraft || curr.State == "MERGED" || curr.State == "CLOSED"
	if clearClock {
		return reminderLifecycle{}
	}

	// Clock-start conditions (SPEC 7.3 first bullet): open, not
	// draft, not approved, not effective-CR (both covered by the
	// clear branch above, restated here so the predicate reads
	// whole), review requested from someone or team_asked_at set,
	// and owner entered the ask-team phase (self_reviewed_at or
	// team_asked_at set). CODEOWNERS auto-requests alone therefore
	// never start the clock.
	canRun := curr.State == "OPEN" && !curr.IsDraft && !after.Approved &&
		!after.EffectiveChangesRequested &&
		(len(curr.ReviewRequests) > 0 || in.Tracked.TeamAskedAt != nil) &&
		(in.Tracked.SelfReviewedAt != nil || in.Tracked.TeamAskedAt != nil)
	if !canRun {
		return reminderLifecycle{
			WaitingSince:   cloneTimePtr(in.WaitingSince),
			LastRemindedAt: cloneTimePtr(in.LastRemindedAt),
		}
	}

	waiting := cloneTimePtr(in.WaitingSince)
	lastReminded := cloneTimePtr(in.LastRemindedAt)
	if freshTeamAsked(in, waiting) {
		waiting = cloneTimePtr(in.Tracked.TeamAskedAt)
		lastReminded = nil
	} else if waiting == nil {
		started := now
		waiting = &started
	}

	timeout, repeat := resolveReminderDurations(in)
	if waiting != nil && !after.Snoozed &&
		!now.Before(waiting.Add(timeout)) &&
		(lastReminded == nil || !now.Before(lastReminded.Add(repeat))) {
		stamped := now
		return reminderLifecycle{WaitingSince: waiting, LastRemindedAt: &stamped, Due: true}
	}
	return reminderLifecycle{WaitingSince: waiting, LastRemindedAt: lastReminded}
}

// freshTeamAsked reports whether team_asked_at was set (or reset)
// after the last successful poll and after the current clock origin
// — i.e. a mark this poll is the first to observe. Precisely:
//
//	team_asked_at != nil
//	&& (LastPollAt == nil || team_asked_at.After(*LastPollAt))
//	&& (waitingSince == nil || team_asked_at.After(*waitingSince))
//
// The LastPollAt clause is what makes the reset fire exactly once:
// the poll that first observes the mark becomes the last successful
// poll, so later polls see team_asked_at <= LastPollAt. The
// waitingSince clause is the belt-and-braces guard for polls that
// did not advance generated_at (per-repo partial failures): after a
// reset waiting_since == team_asked_at, so the strict After fails
// and the clock is not reset a second time. A mark backdated to or
// before waiting_since / the last poll is not fresh.
func freshTeamAsked(in DetectInput, waitingSince *time.Time) bool {
	if in.Tracked.TeamAskedAt == nil {
		return false
	}
	ta := *in.Tracked.TeamAskedAt
	if in.LastPollAt != nil && !ta.After(*in.LastPollAt) {
		return false
	}
	if waitingSince != nil && !ta.After(*waitingSince) {
		return false
	}
	return true
}

// resolveReminderDurations resolves timeout/repeat with precedence
// PR > feature > config per field, falling back to the SPEC 4.1
// example defaults (48h / 24h) when the whole chain is absent.
func resolveReminderDurations(in DetectInput) (timeout, repeat time.Duration) {
	timeoutHours := pickReminderHours(
		reminderField(in.Tracked.Reminder, func(c *store.ReminderConfig) int { return c.TimeoutHours }),
		reminderField(in.FeatureReminder, func(c *store.ReminderConfig) int { return c.TimeoutHours }),
		in.ConfigReminder.TimeoutHours)
	repeatHours := pickReminderHours(
		reminderField(in.Tracked.Reminder, func(c *store.ReminderConfig) int { return c.RepeatHours }),
		reminderField(in.FeatureReminder, func(c *store.ReminderConfig) int { return c.RepeatHours }),
		in.ConfigReminder.RepeatHours)
	if timeoutHours == 0 {
		timeoutHours = 48
	}
	if repeatHours == 0 {
		repeatHours = 24
	}
	return time.Duration(timeoutHours) * time.Hour, time.Duration(repeatHours) * time.Hour
}

func reminderField(c *store.ReminderConfig, get func(*store.ReminderConfig) int) int {
	if c == nil {
		return 0
	}
	return get(c)
}

func pickReminderHours(values ...int) int {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}

// --- helpers ---------------------------------------------------------------

func isTerminalGitHubState(state string) bool {
	return state == "MERGED" || state == "CLOSED"
}
