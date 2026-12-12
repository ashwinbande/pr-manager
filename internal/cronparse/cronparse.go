// Package cronparse is the single parse entry point for schedule cron
// expressions (SPEC-HOOKS-V2 §6, spike D1). Kept separate from poll so
// validation, the poll scheduler, and the CLI share one parser.
package cronparse

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// 5-field standard parser with descriptors — same options cron.New()
// uses, minus the runner. Seconds-field (6-field) expressions fail.
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Parse parses expr (5-field cron or @descriptor). tz is trimmed; a
// non-empty tz is validated with time.LoadLocation, then applied via
// the CRON_TZ= prefix. Blank tz omits the prefix — the schedule then
// carries the time.Local sentinel location, which Next treats as
// "use the input time's location" (production passes time.Now(), i.e.
// the daemon local zone).
//
// @every is rejected here: the library parser accepts it as a
// ConstantDelaySchedule, but a duration schedule conflicts with
// poll-cadence slot evaluation (§6). An embedded CRON_TZ=/TZ= prefix
// in expr is likewise rejected — the timezone field is the only way
// to set a zone (single precedence rule, §6).
func Parse(expr, tz string) (cron.Schedule, error) {
	trimmed := strings.TrimSpace(expr)
	first := firstField(trimmed)
	if strings.HasPrefix(first, "CRON_TZ=") || strings.HasPrefix(first, "TZ=") {
		return nil, fmt.Errorf("cronparse: embedded CRON_TZ/TZ not allowed (use timezone field)")
	}
	if first == "@every" {
		return nil, fmt.Errorf("cronparse: @every schedules are not allowed: %q", expr)
	}
	if tz = strings.TrimSpace(tz); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return nil, fmt.Errorf("cronparse: invalid timezone %q: %w", tz, err)
		}
		trimmed = "CRON_TZ=" + tz + " " + trimmed
	}
	return parser.Parse(trimmed)
}

// NextDue returns the next slot strictly after from, where from is
// max(now, lastSlot) when lastSlot is set, else now (ticket D5
// next-due definition): a last slot in the future (clock skew)
// pushes the computation forward from that slot instead of
// reporting a slot at or before it. A parse failure is returned as
// the error; a schedule robfig gives up on (zero Next) is an error
// too, so callers can surface one per-entry error string.
func NextDue(expr, tz string, lastSlot *time.Time, now time.Time) (time.Time, error) {
	sched, err := Parse(expr, tz)
	if err != nil {
		return time.Time{}, err
	}
	from := now
	if lastSlot != nil && lastSlot.After(from) {
		from = *lastSlot
	}
	next := sched.Next(from)
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cronparse: no next slot for %q within search window", expr)
	}
	return next, nil
}

func firstField(s string) string {
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i]
	}
	return s
}
