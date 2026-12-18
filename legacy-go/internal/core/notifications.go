package core

import (
	"errors"
	"io/fs"
	"time"

	"pr-manager/internal/config"
	"pr-manager/internal/hooks"
)

// Notification is the read view of one fired notification in history
// (issue #29): one successfully fired notify record from actions.log.
type Notification struct {
	Timestamp time.Time `json:"timestamp"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	PRURL     string    `json:"pr_url,omitempty"`
	Feature   string    `json:"feature,omitempty"`
	Source    string    `json:"source"`
	Action    string    `json:"action,omitempty"`
	Event     string    `json:"event"`
	Scope     string    `json:"scope"`
	Schedule  string    `json:"schedule,omitempty"`
	Via       string    `json:"via"`
}

// NotificationHistoryView is the global history result (issue #29).
type NotificationHistoryView struct {
	Notifications []Notification `json:"notifications"`
	HistoryDays   int            `json:"history_days"`
}

// NotificationHistory returns every successfully fired notification in
// the retention window (notifications_history_days, default 3),
// newest first, across all PRs/features. Live actions.log only.
// A missing config.yaml reads as the default window; an invalid
// configured value is an error, never a silent fallback.
func (s *Service) NotificationHistory() (NotificationHistoryView, error) {
	if err := s.requireStore(); err != nil {
		return NotificationHistoryView{}, err
	}
	days := config.DefaultNotificationsHistoryDays
	f, err := s.Store.LoadConfig()
	switch {
	case err == nil:
		d, derr := config.EffectiveNotificationsHistoryDays(f)
		if derr != nil {
			return NotificationHistoryView{}, usageError("config_invalid", derr.Error(), "Fix config.yaml; run 'pr-manager config validate'")
		}
		days = d
	case errors.Is(err, fs.ErrNotExist):
		// absent config -> default window
	default:
		return NotificationHistoryView{}, err
	}
	// AddDate, not days*24h: a huge valid value (e.g. 1000000) would
	// overflow time.Duration and wrap the cutoff into the future.
	since := s.now().AddDate(0, 0, -days)
	entries, err := hooks.ReadTailFiltered(s.Store.ActionsLogPath(),
		hooks.LogFilter{Kind: "notify", Since: since}, -1)
	if err != nil {
		return NotificationHistoryView{}, err
	}
	out := make([]Notification, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if !hooks.IsFiredNotification(e) {
			continue
		}
		source := e.Source
		if source == "" {
			source = "notify"
		}
		out = append(out, Notification{
			Timestamp: e.Ts, Title: e.RenderedNotifyTitle, Body: e.RenderedCommand,
			PRURL: e.PRURL, Feature: e.Feature, Source: source, Action: e.Action,
			Event: e.Event, Scope: e.Scope, Schedule: e.Schedule, Via: e.Via,
		})
	}
	return NotificationHistoryView{Notifications: out, HistoryDays: days}, nil
}
