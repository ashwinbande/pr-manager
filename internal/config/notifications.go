package config

import (
	"fmt"
	"strconv"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// DefaultNotificationsHistoryDays is the notification-history retention
// window when notifications_history_days is absent (issue #29).
const DefaultNotificationsHistoryDays = 3

// EffectiveNotificationsHistoryDays resolves notifications_history_days
// from the raw config node tree: absent yields the default; present
// but null, or defined more than once, is an error;
// any present value must be a positive !!int. It walks the node tree
// (not the decoded struct) because yaml.v3 decodes 1.5 into an int as
// 1 without error, and an explicit 0 must not read as absent.
func EffectiveNotificationsHistoryDays(f *store.NodeFile) (int, error) {
	if f == nil {
		return DefaultNotificationsHistoryDays, nil
	}
	root, err := f.RootMapping()
	if err != nil {
		return 0, err
	}
	count := 0
	var value *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "notifications_history_days" {
			count++
			value = root.Content[i+1]
		}
	}
	if count > 1 {
		return 0, fmt.Errorf("notifications_history_days: defined more than once")
	}
	if count == 0 {
		return DefaultNotificationsHistoryDays, nil
	}
	if isNullNode(value) {
		return 0, fmt.Errorf("notifications_history_days: must be a positive integer, got %q", value.Value)
	}
	if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
		return 0, fmt.Errorf("notifications_history_days: must be a positive integer, got %q", value.Value)
	}
	n, err := strconv.Atoi(value.Value)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("notifications_history_days: must be a positive integer, got %q", value.Value)
	}
	return n, nil
}
