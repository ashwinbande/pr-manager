// Command tolerantdiff decodes one tracking.yaml with the Go tolerant decoder
// (store.DecodeTrackingTolerant) and prints what the poll would see: one line
// per skipped unit (SkippedUnit.String), then one summary line per feature.
// The Go side of the tolerant-decode differential test in
// rust/crates/prm-daemon/tests.
//
// Usage: tolerantdiff <configDir>
//
// Reads <configDir>/tracking.yaml only. Never touches the network.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"pr-manager/internal/store"
)

func main() {
	if len(os.Args) != 2 {
		fail(errors.New("usage: tolerantdiff <configDir>"))
	}
	st, err := store.New(os.Args[1])
	if err != nil {
		fail(err)
	}
	f, err := st.LoadTracking()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		fail(err)
	}
	tr, skipped, err := store.DecodeTrackingTolerant(f)
	for _, s := range skipped {
		fmt.Println(s.String())
	}
	if err != nil {
		fmt.Println("ERROR")
		return
	}
	for _, feat := range tr.Features {
		fmt.Printf("feature %q hooks=%d vars=%d schedules=%d prs=%d on_merged=%q\n",
			feat.Name, len(feat.Hooks), len(feat.Vars), len(feat.Schedules), len(feat.PRs), feat.OnMerged)
		for _, pr := range feat.PRs {
			fmt.Printf("  pr %s hooks=%d vars=%d schedules=%d\n", pr.URL, len(pr.Hooks), len(pr.Vars), len(pr.Schedules))
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "tolerantdiff:", err)
	os.Exit(1)
}
