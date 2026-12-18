package daemon

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Launchd identity (SPEC section 6).
const (
	Label         = "com.pr-manager.daemon"
	PlistFileName = Label + ".plist"
)

// Fallback PATH entries appended at install when no config override
// applies (SPEC 6: gh & friends typically live in one of these).
var FallbackPATHEntries = []string{"/opt/homebrew/bin", "/usr/local/bin"}

// PlistPathForHome returns <home>/Library/LaunchAgents/com.pr-manager.daemon.plist.
func PlistPathForHome(home string) (string, error) {
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(home, "Library", "LaunchAgents", PlistFileName), nil
}

// DefaultPlistPath returns the plist path under the current user's home.
func DefaultPlistPath() (string, error) { return PlistPathForHome("") }

// BuildPATH computes the plist EnvironmentVariables.PATH at install
// time (SPEC 4.1/6): an explicit config override is used verbatim;
// otherwise the captured PATH with the standard fallbacks appended,
// deduplicated preserving first occurrence (empty entries dropped).
func BuildPATH(captured, override string) string {
	if override != "" {
		return override
	}
	seen := map[string]bool{}
	var out []string
	add := func(entry string) {
		if entry == "" || seen[entry] {
			return
		}
		seen[entry] = true
		out = append(out, entry)
	}
	for _, entry := range strings.Split(captured, ":") {
		add(entry)
	}
	for _, entry := range FallbackPATHEntries {
		add(entry)
	}
	return strings.Join(out, ":")
}

// PATHContains reports whether pathEnv (a colon-separated PATH) contains
// dir, comparing cleaned entries so a trailing slash never matters.
func PATHContains(pathEnv, dir string) bool {
	if dir == "" {
		return false
	}
	want := filepath.Clean(dir)
	for _, entry := range strings.Split(pathEnv, ":") {
		if entry != "" && filepath.Clean(entry) == want {
			return true
		}
	}
	return false
}

// ProgramArguments builds the plist ProgramArguments for
// `pr-manager daemon run`, with --config-dir only for a non-default dir.
func ProgramArguments(binaryPath, configDir string, includeConfigDir bool) []string {
	args := []string{binaryPath, "daemon", "run"}
	if includeConfigDir {
		args = append(args, "--config-dir", configDir)
	}
	return args
}

// IsDefaultConfigDir reports whether configDir is the SPEC section 4
// default (~/.config/pr-manager) under home.
func IsDefaultConfigDir(configDir, home string) bool {
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		home = h
	}
	return filepath.Clean(configDir) == filepath.Clean(filepath.Join(home, ".config", "pr-manager"))
}

// PlistParams is everything GeneratePlist needs.
type PlistParams struct {
	BinaryPath       string
	ConfigDir        string
	IncludeConfigDir bool
	// Environment is the full EnvironmentVariables dict (PATH already
	// resolved by the caller via BuildPATH). Keys are emitted sorted.
	Environment map[string]string
}

// GeneratePlist renders the launchd plist (SPEC 6): Label, absolute
// binary + `daemon run` (+ --config-dir when non-default), RunAtLoad,
// KeepAlive, stdout/stderr to <config-dir>/daemon.log, and the
// EnvironmentVariables dict. Output is deterministic (sorted env keys,
// XML-escaped values) so golden tests can pin it byte-for-byte.
func GeneratePlist(p PlistParams) ([]byte, error) {
	if strings.TrimSpace(p.BinaryPath) == "" {
		return nil, errors.New("daemon: plist binary path is empty")
	}
	if strings.TrimSpace(p.ConfigDir) == "" {
		return nil, errors.New("daemon: plist config dir is empty")
	}
	logPath := filepath.Join(p.ConfigDir, "daemon.log")
	args := ProgramArguments(p.BinaryPath, p.ConfigDir, p.IncludeConfigDir)

	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	writeKeyString := func(key, value string) {
		b.WriteString("<key>")
		_ = xml.EscapeText(&b, []byte(key))
		b.WriteString("</key>\n<string>")
		_ = xml.EscapeText(&b, []byte(value))
		b.WriteString("</string>\n")
	}
	writeKeyString("Label", Label)
	b.WriteString("<key>ProgramArguments</key>\n<array>\n")
	for _, arg := range args {
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(arg))
		b.WriteString("</string>\n")
	}
	b.WriteString("</array>\n")
	b.WriteString("<key>RunAtLoad</key>\n<true/>\n<key>KeepAlive</key>\n<true/>\n")
	writeKeyString("StandardOutPath", logPath)
	writeKeyString("StandardErrorPath", logPath)
	if len(p.Environment) > 0 {
		keys := make([]string, 0, len(p.Environment))
		for k := range p.Environment {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("<key>EnvironmentVariables</key>\n<dict>\n")
		for _, k := range keys {
			writeKeyString(k, p.Environment[k])
		}
		b.WriteString("</dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return []byte(b.String()), nil
}

// PlistInfo is the parsed view of an installed plist that pr-manager reads
// back (doctor's launchd-PATH check, daemon status).
type PlistInfo struct {
	Label             string
	ProgramArguments  []string
	RunAtLoad         bool
	KeepAlive         bool
	StandardOutPath   string
	StandardErrorPath string
	Environment       map[string]string
}

// EnvPATH returns EnvironmentVariables.PATH ("" when absent).
func (p PlistInfo) EnvPATH() string {
	if p.Environment == nil {
		return ""
	}
	return p.Environment["PATH"]
}

// ReadPlist reads and parses the plist at path. present is false only
// when the file is absent; a present-but-unparseable file returns
// present=true with a non-nil err.
func ReadPlist(path string) (PlistInfo, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return PlistInfo{}, false, nil
	}
	if err != nil {
		return PlistInfo{}, true, err
	}
	info, perr := ParsePlist(data)
	if perr != nil {
		return PlistInfo{}, true, perr
	}
	return info, true, nil
}

// ParsePlist parses plist XML into a PlistInfo. It handles the
// dict/array/string/bool/integer subset plists use here and tolerates
// unknown keys elsewhere in the dict.
func ParsePlist(data []byte) (PlistInfo, error) {
	parser := &plistParser{dec: xml.NewDecoder(bytes.NewReader(data))}
	root, err := parser.parseDocument()
	if err != nil {
		return PlistInfo{}, err
	}
	dict, ok := root.(map[string]any)
	if !ok {
		return PlistInfo{}, fmt.Errorf("plist root is %T, want dict", root)
	}
	info := PlistInfo{Environment: map[string]string{}}
	if v, ok := dict["Label"].(string); ok {
		info.Label = v
	}
	if arr, ok := dict["ProgramArguments"].([]any); ok {
		for _, item := range arr {
			if s, ok := item.(string); ok {
				info.ProgramArguments = append(info.ProgramArguments, s)
			}
		}
	}
	if v, ok := dict["RunAtLoad"].(bool); ok {
		info.RunAtLoad = v
	}
	if v, ok := dict["KeepAlive"].(bool); ok {
		info.KeepAlive = v
	}
	if v, ok := dict["StandardOutPath"].(string); ok {
		info.StandardOutPath = v
	}
	if v, ok := dict["StandardErrorPath"].(string); ok {
		info.StandardErrorPath = v
	}
	if env, ok := dict["EnvironmentVariables"].(map[string]any); ok {
		for k, v := range env {
			if s, ok := v.(string); ok {
				info.Environment[k] = s
			}
		}
	}
	return info, nil
}

// plistParser is a tiny token-stream plist reader.
type plistParser struct {
	dec *xml.Decoder
	eof bool
}

func (p *plistParser) next() (xml.Token, error) {
	if p.eof {
		return nil, io.EOF
	}
	tok, err := p.dec.Token()
	if errors.Is(err, io.EOF) {
		p.eof = true
	}
	return tok, err
}

// nextStartOrEnd returns the next significant token (StartElement or
// EndElement), skipping whitespace text, comments, directives and
// processing instructions. Container loops use it so the whitespace
// before a closing tag is not mistaken for content.
func (p *plistParser) nextStartOrEnd() (xml.Token, error) {
	for {
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement, xml.EndElement:
			return tok, nil
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return nil, fmt.Errorf("plist: unexpected text %q", strings.TrimSpace(string(t)))
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			continue
		}
	}
}

// nextStart returns the next StartElement, skipping whitespace text,
// comments, directives and processing instructions.
func (p *plistParser) nextStart() (xml.StartElement, error) {
	for {
		tok, err := p.next()
		if err != nil {
			return xml.StartElement{}, fmt.Errorf("plist: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return t, nil
		case xml.CharData:
			if strings.TrimSpace(string(t)) != "" {
				return xml.StartElement{}, fmt.Errorf("plist: unexpected text %q", strings.TrimSpace(string(t)))
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			continue
		case xml.EndElement:
			return xml.StartElement{}, fmt.Errorf("plist: unexpected </%s>", t.Name.Local)
		}
	}
}

func (p *plistParser) parseDocument() (any, error) {
	start, err := p.nextStart()
	if err != nil {
		return nil, err
	}
	if start.Name.Local == "plist" {
		inner, err := p.nextStart()
		if err != nil {
			return nil, err
		}
		return p.parseValue(inner)
	}
	return p.parseValue(start)
}

// textContent consumes character data until the matching end element.
func (p *plistParser) textContent(name string) (string, error) {
	var b strings.Builder
	for {
		tok, err := p.next()
		if err != nil {
			return "", fmt.Errorf("plist: reading <%s>: %w", name, err)
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.WriteString(string(t))
		case xml.EndElement:
			if t.Name.Local != name {
				return "", fmt.Errorf("plist: expected </%s>, got </%s>", name, t.Name.Local)
			}
			return b.String(), nil
		case xml.StartElement:
			return "", fmt.Errorf("plist: unexpected <%s> inside <%s>", t.Name.Local, name)
		}
	}
}

func (p *plistParser) parseValue(start xml.StartElement) (any, error) {
	switch start.Name.Local {
	case "dict":
		out := map[string]any{}
		for {
			tok, err := p.nextStartOrEnd()
			if err != nil {
				return nil, fmt.Errorf("plist: reading dict: %w", err)
			}
			if end, ok := tok.(xml.EndElement); ok {
				if end.Name.Local != "dict" {
					return nil, fmt.Errorf("plist: expected </dict>, got </%s>", end.Name.Local)
				}
				return out, nil
			}
			keyStart := tok.(xml.StartElement)
			if keyStart.Name.Local != "key" {
				return nil, fmt.Errorf("plist: expected <key> in dict, got <%s>", keyStart.Name.Local)
			}
			key, err := p.textContent("key")
			if err != nil {
				return nil, err
			}
			valStart, err := p.nextStart()
			if err != nil {
				return nil, err
			}
			val, err := p.parseValue(valStart)
			if err != nil {
				return nil, err
			}
			out[key] = val
		}
	case "array":
		out := []any{}
		for {
			tok, err := p.nextStartOrEnd()
			if err != nil {
				return nil, fmt.Errorf("plist: reading array: %w", err)
			}
			if end, ok := tok.(xml.EndElement); ok {
				if end.Name.Local != "array" {
					return nil, fmt.Errorf("plist: expected </array>, got </%s>", end.Name.Local)
				}
				return out, nil
			}
			elStart := tok.(xml.StartElement)
			val, err := p.parseValue(elStart)
			if err != nil {
				return nil, err
			}
			out = append(out, val)
		}
	case "string":
		return p.textContent("string")
	case "true", "false":
		if _, err := p.textContent(start.Name.Local); err != nil {
			// <true/> arrives as start+end with no text; textContent
			// handles that (immediate end). Any error here is real.
			return nil, err
		}
		return start.Name.Local == "true", nil
	case "integer":
		text, err := p.textContent("integer")
		if err != nil {
			return nil, err
		}
		n, cerr := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if cerr != nil {
			return nil, fmt.Errorf("plist: bad integer %q", text)
		}
		return n, nil
	case "real":
		return p.textContent("real")
	default:
		return nil, fmt.Errorf("plist: unsupported <%s>", start.Name.Local)
	}
}
