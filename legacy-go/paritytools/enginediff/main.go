// Command enginediff runs Go's event detection (internal/engine.Detect) over
// a scenario file, one poll per step, and prints the per-step results as JSON.
// The Rust differential test (prm-core/tests/engine_parity.rs) builds it, runs
// it on the same scenario and compares the output with prm-core's engine.
//
// Scenario YAML: feature, repo, url, require_ci, tracked, feature_reminder,
// config_reminder, and steps. Each step has now, pr, and optional tracked and
// siblings. A step's tracked replaces the one carried from earlier steps.
// Between steps the command carries state the way the poll does: the
// previous snapshot, EventValues, waiting_since, last_reminded_at, the
// unresolved epoch, the persisted CR set, and last_poll_at.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

type sibling struct {
	Number   int    `yaml:"number"`
	Position int    `yaml:"position"`
	State    string `yaml:"state"`
}

type step struct {
	Now      time.Time        `yaml:"now"`
	PR       github.PR        `yaml:"pr"`
	Tracked  *store.TrackedPR `yaml:"tracked"`
	Siblings *[]sibling       `yaml:"siblings"`
}

type scenario struct {
	Feature         string                `yaml:"feature"`
	Repo            string                `yaml:"repo"`
	URL             string                `yaml:"url"`
	RequireCI       bool                  `yaml:"require_ci"`
	Tracked         store.TrackedPR       `yaml:"tracked"`
	FeatureReminder *store.ReminderConfig `yaml:"feature_reminder"`
	ConfigReminder  store.ReminderConfig  `yaml:"config_reminder"`
	Steps           []step                `yaml:"steps"`
}

type evValue struct {
	Observed string `json:"observed"`
	Fired    string `json:"fired"`
}

type stepOut struct {
	Events          []engine.Event     `json:"events"`
	EventValues     map[string]evValue `json:"event_values"`
	WaitingSince    *time.Time         `json:"waiting_since"`
	LastRemindedAt  *time.Time         `json:"last_reminded_at"`
	UnresolvedEpoch int                `json:"unresolved_epoch"`
	CRReviewers     []string           `json:"cr_reviewers"`
	StackBlockedBy  int                `json:"stack_blocked_by"`
}

func toSiblings(in []sibling) []engine.Sibling {
	out := make([]engine.Sibling, 0, len(in))
	for _, s := range in {
		out = append(out, engine.Sibling{Number: s.Number, Position: s.Position, State: s.State})
	}
	return out
}

func run(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var sc scenario
	if err := yaml.Unmarshal(raw, &sc); err != nil {
		return fmt.Errorf("scenario: %w", err)
	}

	tracked := sc.Tracked
	var prev *github.PR
	var beforeSibs []engine.Sibling
	var siblings []engine.Sibling
	values := map[string]store.EventValue{}
	var waiting, lastRemind, lastPoll *time.Time
	epoch := 0
	persisted := []string{}
	outs := []stepOut{}

	for _, st := range sc.Steps {
		if st.Tracked != nil {
			tracked = *st.Tracked
		}
		if st.Siblings != nil {
			siblings = toSiblings(*st.Siblings)
		}
		cur := st.PR
		in := engine.DetectInput{
			URL:                  sc.URL,
			Feature:              sc.Feature,
			Repo:                 sc.Repo,
			Previous:             prev,
			Current:              cur,
			Tracked:              tracked,
			RequireCI:            sc.RequireCI,
			FeatureReminder:      sc.FeatureReminder,
			ConfigReminder:       sc.ConfigReminder,
			PersistedCRReviewers: persisted,
			WaitingSince:         waiting,
			LastRemindedAt:       lastRemind,
			UnresolvedEpoch:      epoch,
			EventValues:          copyValues(values),
			BeforeSiblings:       beforeSibs,
			AfterSiblings:        siblings,
			LastPollAt:           lastPoll,
		}
		res := engine.Detect(in, st.Now)

		out := stepOut{
			Events:          res.Events,
			EventValues:     map[string]evValue{},
			WaitingSince:    res.WaitingSince,
			LastRemindedAt:  res.LastRemindedAt,
			UnresolvedEpoch: res.UnresolvedEpoch,
			CRReviewers:     res.CRReviewers,
			StackBlockedBy:  res.StackBlockedBy,
		}
		if out.Events == nil {
			out.Events = []engine.Event{}
		}
		if out.CRReviewers == nil {
			out.CRReviewers = []string{}
		}
		for k, v := range res.EventValues {
			out.EventValues[k] = evValue{Observed: v.Observed, Fired: v.Fired}
		}
		outs = append(outs, out)

		// Carry the state the poll would persist into the next step.
		snapshot := cur
		prev = &snapshot
		values = res.EventValues
		waiting = res.WaitingSince
		lastRemind = res.LastRemindedAt
		epoch = res.UnresolvedEpoch
		persisted = res.CRReviewers
		now := st.Now
		lastPoll = &now
		beforeSibs = siblings
	}

	enc := json.NewEncoder(os.Stdout)
	return enc.Encode(outs)
}

func copyValues(in map[string]store.EventValue) map[string]store.EventValue {
	out := make(map[string]store.EventValue, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: enginediff <scenario.yaml>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "enginediff:", err)
		os.Exit(1)
	}
}
