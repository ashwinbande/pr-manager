package config

import (
	"strings"
	"testing"
)

func TestNotificationsHistoryDaysValidate(t *testing.T) {
	valid := "config_version: 1\nnotifications_history_days: 1\n"
	_, f, _ := writeAndLoad(t, valid)
	if r := Validate(f, true); r.HasErrors() {
		t.Fatalf("valid value rejected: %v", r.Errors)
	}

	cases := []struct{ name, content, wantErr string }{
		{"zero", "config_version: 1\nnotifications_history_days: 0\n", "notifications_history_days"},
		{"negative", "config_version: 1\nnotifications_history_days: -1\n", "notifications_history_days"},
		{"non-integer string", "config_version: 1\nnotifications_history_days: abc\n", "notifications_history_days"},
		{"float", "config_version: 1\nnotifications_history_days: 1.5\n", "notifications_history_days"},
		{"present null", "config_version: 1\nnotifications_history_days:\n", "notifications_history_days"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, f, _ := writeAndLoad(t, tc.content)
			r := Validate(f, false)
			if !r.HasErrors() || !strings.Contains(errorText(r), tc.wantErr) {
				t.Fatalf("errors=%q, want substring %q", errorText(r), tc.wantErr)
			}
		})
	}
}

func TestEffectiveNotificationsHistoryDays(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    int
		wantErr bool
	}{
		{"absent", "config_version: 1\n", 3, false},
		{"one", "config_version: 1\nnotifications_history_days: 1\n", 1, false},
		{"seven", "config_version: 1\nnotifications_history_days: 7\n", 7, false},
		{"zero", "config_version: 1\nnotifications_history_days: 0\n", 0, true},
		{"negative", "config_version: 1\nnotifications_history_days: -1\n", 0, true},
		{"float truncates in decode but must error", "config_version: 1\nnotifications_history_days: 1.5\n", 0, true},
		{"string", "config_version: 1\nnotifications_history_days: abc\n", 0, true},
		{"present null", "config_version: 1\nnotifications_history_days:\n", 0, true},
		{"duplicate key", "config_version: 1\nnotifications_history_days: 3\nnotifications_history_days: 7\n", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, f, _ := writeAndLoad(t, tc.content)
			got, err := EffectiveNotificationsHistoryDays(f)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("got %d, want error", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %d err %v, want %d", got, err, tc.want)
			}
		})
	}
	if got, err := EffectiveNotificationsHistoryDays(nil); err != nil || got != DefaultNotificationsHistoryDays {
		t.Fatalf("nil file: got %d err %v, want default %d", got, err, DefaultNotificationsHistoryDays)
	}
}
