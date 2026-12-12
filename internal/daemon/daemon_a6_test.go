package daemon

import (
	"errors"
	"testing"

	"pr-manager/internal/store"
)

// A6 daemon-start bar (SPEC-HOOKS-V2 D24, section 7): ValidateConfig
// stays config-only. A bad tracking entry never refuses the daemon;
// a bad config global var does.
func TestValidateConfigIgnoresBadTracking(t *testing.T) {
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	writeTestFile(t, s.ConfigPath(), "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n")
	writeTestFile(t, s.TrackingPath(), "tracking_version: 1\nfeatures:\n  - name: Feature\n"+
		"    vars:\n      \"bad key\": x\n"+
		"    prs:\n      - url: https://github.com/delightiq/diq-backend/pull/7002\n"+
		"        hooks:\n          bogus_event:\n            - command: 'echo \"{{title}}\"'\n")
	if err := ValidateConfig(s); err != nil {
		t.Fatalf("ValidateConfig with bad tracking = %v, want nil (tracking must never refuse the daemon)", err)
	}
}

func TestValidateConfigRefusesBadGlobalVar(t *testing.T) {
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	writeTestFile(t, s.ConfigPath(), "config_version: 1\nvars:\n  \"bad key\": x\n")
	if err := ValidateConfig(s); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ValidateConfig with bad global var = %v, want ErrInvalidConfig (config bar)", err)
	}
}
