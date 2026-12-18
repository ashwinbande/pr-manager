// Command hookdiff runs Go's placeholder renderer (internal/hooks.Render) on
// JSON cases, and reads actions.log files with hooks.ReadTail. The Rust tests
// (prm-core/tests/hooks_parity.rs) build it, run it on the same inputs and
// compare the output with prm-core's hooks module.
//
//	hookdiff render <cases.json>   prints one JSON result per case
//	hookdiff readtail <actions.log> prints the last 100 entries as JSON
//
// A case is {"command", "ctx" (EventContext JSON), "vars" (var name to JSON
// value)}. Vars are converted to YAML nodes, the form the store keeps.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

type renderCase struct {
	Command string                     `json:"command"`
	Ctx     engine.EventContext        `json:"ctx"`
	Vars    map[string]json.RawMessage `json:"vars"`
}

type renderResult struct {
	OK     *string `json:"ok,omitempty"`
	Unset  string  `json:"unset,omitempty"`
	Error  string  `json:"error,omitempty"`
}

func varsFrom(raw map[string]json.RawMessage) (store.VarMap, error) {
	out := store.VarMap{}
	for key, value := range raw {
		var v any
		if err := json.Unmarshal(value, &v); err != nil {
			return nil, err
		}
		b, err := yaml.Marshal(v)
		if err != nil {
			return nil, err
		}
		var node yaml.Node
		if err := yaml.Unmarshal(b, &node); err != nil {
			return nil, err
		}
		out[key] = &node
	}
	return out, nil
}

func renderCases(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cases []renderCase
	if err := json.Unmarshal(data, &cases); err != nil {
		return err
	}
	results := make([]renderResult, 0, len(cases))
	for _, c := range cases {
		vars, err := varsFrom(c.Vars)
		if err != nil {
			return err
		}
		rendered, rerr := hooks.Render(c.Command, c.Ctx, vars)
		var res renderResult
		var unset *hooks.UnsetVarError
		switch {
		case rerr == nil:
			res.OK = &rendered
		case errors.As(rerr, &unset):
			res.Unset = unset.Var
			res.Error = rerr.Error()
		default:
			res.Error = rerr.Error()
		}
		results = append(results, res)
	}
	return json.NewEncoder(os.Stdout).Encode(results)
}

func readTail(path string) error {
	entries, err := hooks.ReadTail(path, "", 100)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(entries)
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: hookdiff render <cases.json> | readtail <actions.log>")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "render":
		err = renderCases(os.Args[2])
	case "readtail":
		err = readTail(os.Args[2])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
