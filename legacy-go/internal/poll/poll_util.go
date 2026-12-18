package poll

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ParsePRURL parses a canonical tracked PR URL
// (https://github.com/<owner>/<repo>/pull/<number>, SPEC sections 4.1
// and 5) into its repo ("<owner>/<repo>") and PR number. Anything else
// — other hosts, other schemes, extra path segments, a missing or
// non-positive number — is an error.
func ParsePRURL(raw string) (repo string, number int, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, fmt.Errorf("invalid PR URL %q: %w", raw, err)
	}
	if u.Scheme != "https" || u.Host != "github.com" || u.RawQuery != "" || u.Fragment != "" {
		return "", 0, fmt.Errorf("invalid PR URL %q: want https://github.com/<owner>/<repo>/pull/<number>", raw)
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] != "pull" {
		return "", 0, fmt.Errorf("invalid PR URL %q: want https://github.com/<owner>/<repo>/pull/<number>", raw)
	}
	n, convErr := strconv.Atoi(parts[3])
	if convErr != nil || n <= 0 {
		return "", 0, fmt.Errorf("invalid PR URL %q: %q is not a positive PR number", raw, parts[3])
	}
	return parts[0] + "/" + parts[1], n, nil
}

// ClampPollIntervalSeconds applies the SPEC section 4.1 clamp
// ([15, 3600]); a non-positive value (absent key) means the 90s default.
func ClampPollIntervalSeconds(seconds int) int {
	if seconds <= 0 {
		return DefaultPollIntervalSeconds
	}
	if seconds < MinPollIntervalSeconds {
		return MinPollIntervalSeconds
	}
	if seconds > MaxPollIntervalSeconds {
		return MaxPollIntervalSeconds
	}
	return seconds
}

// BackoffDelaySeconds computes the post-failure poll delay (SPEC
// section 5): the clamped base interval doubled once per consecutive
// failure, capped at 15 minutes. The daemon (Task 10) waits this long
// after a failed poll; success stores 0 and uses the base interval.
func BackoffDelaySeconds(baseSeconds, consecutiveFailures int) int {
	delay := ClampPollIntervalSeconds(baseSeconds)
	for i := 0; i < consecutiveFailures; i++ {
		delay *= 2
		if delay >= MaxBackoffSeconds {
			return MaxBackoffSeconds
		}
	}
	if delay > MaxBackoffSeconds {
		return MaxBackoffSeconds
	}
	return delay
}

func formatPollError(now time.Time, failures map[string]string) string {
	keys := make([]string, 0, len(failures))
	for k := range failures {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+failures[k])
	}
	return now.Format(time.RFC3339) + ": " + strings.Join(parts, "; ")
}
