package core

// Issue #9: on_merged setting via create options and SetOnMerged.

import (
	"os"
	"strings"
	"testing"
)

func TestOnMergedCreateAndSet(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)

	res, err := svc.CreateFeatureWithOptions("F", nil, CreateFeatureOptions{OnMerged: "remove"})
	if err != nil {
		t.Fatalf("create with on_merged=remove: %v", err)
	}
	if res.Feature.OnMerged != "remove" {
		t.Fatalf("view on_merged = %q, want remove", res.Feature.OnMerged)
	}
	if got := readFile(t, s.TrackingPath()); !strings.Contains(got, "on_merged: remove") {
		t.Fatalf("tracking.yaml missing on_merged: remove:\n%s", got)
	}

	// Same value via create upsert = noop.
	res, err = svc.CreateFeatureWithOptions("F", nil, CreateFeatureOptions{OnMerged: "remove"})
	if err != nil || !res.Noop {
		t.Fatalf("create upsert same on_merged = %+v err=%v, want noop", res, err)
	}

	// Change back to keep via SetOnMerged, then noop on repeat.
	res, err = svc.SetOnMerged("F", "keep")
	if err != nil {
		t.Fatalf("SetOnMerged keep: %v", err)
	}
	if res.Noop || res.Feature.OnMerged != "keep" {
		t.Fatalf("SetOnMerged keep = %+v, want changed keep", res)
	}
	res, err = svc.SetOnMerged("F", "keep")
	if err != nil || !res.Noop {
		t.Fatalf("SetOnMerged keep again = %+v err=%v, want noop", res, err)
	}

	// Bad values rejected exit 2, nothing written.
	before := readFile(t, s.TrackingPath())
	if _, err := svc.SetOnMerged("F", "delete"); err == nil || errExit(t, err) != 2 {
		t.Fatalf("SetOnMerged bad value err = %v, want exit 2", err)
	}
	if _, err := svc.CreateFeatureWithOptions("G", nil, CreateFeatureOptions{OnMerged: "delete"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("create bad on_merged err = %v, want exit 2", err)
	}
	if got := readFile(t, s.TrackingPath()); got != before {
		t.Fatalf("tracking.yaml changed on rejected values:\n%s", got)
	}
	if _, err := svc.SetOnMerged("nope", "remove"); err == nil || errExit(t, err) != 2 {
		t.Fatalf("SetOnMerged unknown feature err = %v, want exit 2", err)
	}
}

func TestSetOnMergedArchivedRejects(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)
	if _, err := svc.ArchiveFeature("F", true); err != nil {
		t.Fatalf("ArchiveFeature: %v", err)
	}
	if _, err := svc.SetOnMerged("F", "remove"); err == nil || errExit(t, err) != 2 {
		t.Fatalf("SetOnMerged on archived err = %v, want exit 2", err)
	}
}

// Review minor 9: a hand-edited invalid value resolves to keep
// but SetOnMerged keep must repair it, not noop.
func TestSetOnMergedKeepRepairsInvalidValue(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)
	content := "tracking_version: 1\nfeatures:\n  - name: F\n    on_merged: delete\n    prs:\n      - url: " + backend7002 + "\n        stack: 1\n"
	if err := os.WriteFile(s.TrackingPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write tracking: %v", err)
	}
	res, err := svc.SetOnMerged("F", "keep")
	if err != nil {
		t.Fatalf("SetOnMerged keep on invalid: %v", err)
	}
	if res.Noop {
		t.Fatalf("SetOnMerged keep on invalid value = noop, want repair write")
	}
	if got := readFile(t, s.TrackingPath()); !strings.Contains(got, "on_merged: keep") || strings.Contains(got, "delete") {
		t.Fatalf("tracking.yaml not repaired:\n%s", got)
	}
}

func TestOnMergedDefaultKeepInView(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)
	view, err := svc.ShowFeature("F")
	if err != nil {
		t.Fatalf("ShowFeature: %v", err)
	}
	if view.OnMerged != "keep" {
		t.Fatalf("default view on_merged = %q, want keep", view.OnMerged)
	}
}
