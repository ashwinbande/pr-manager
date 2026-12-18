// Command polldiff runs the Go poller (internal/poll.PollOnce) over one
// config dir, once per step, with a fixed clock. It prints one JSON line per
// poll: the detected events and the failure keys. The Go side of the poll
// differential test in rust/crates/prm-daemon/tests.
//
// Usage: polldiff <configDir> <polls> <startRFC3339> <stepSeconds>
//
// Reads gh through PATH, so tests put a fake gh first. Never call the real gh.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: polldiff <configDir> <polls> <startRFC3339> <stepSeconds>")
		os.Exit(2)
	}
	polls, err := strconv.Atoi(os.Args[2])
	if err != nil {
		fail(err)
	}
	start, err := time.Parse(time.RFC3339, os.Args[3])
	if err != nil {
		fail(err)
	}
	step, err := strconv.Atoi(os.Args[4])
	if err != nil {
		fail(err)
	}
	st, err := store.New(os.Args[1])
	if err != nil {
		fail(err)
	}
	enc := json.NewEncoder(os.Stdout)
	for i := 0; i < polls; i++ {
		now := start.Add(time.Duration(i*step) * time.Second)
		p := &poll.Poller{Store: st, Client: github.NewClient(), Now: func() time.Time { return now }}
		res, err := p.PollOnce(context.Background())
		if err != nil {
			fail(err)
		}
		failed := make([]string, 0, len(res.Failures))
		for k := range res.Failures {
			failed = append(failed, k)
		}
		sort.Strings(failed)
		if err := enc.Encode(map[string]any{
			"events":   res.Events,
			"failures": failed,
			"fetched":  res.Fetched,
		}); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "polldiff:", err)
	os.Exit(1)
}
