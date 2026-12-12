// Package profile reads and validates .code-intel.json, the committed file
// that says which commands test which paths.
package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/glob"
)

const (
	// DefaultName is the profile's file name at the repository root.
	DefaultName = ".code-intel.json"
	// DefaultBase is the ref changes are measured against when nothing else says.
	DefaultBase = "origin/main"
)

// Backend names.
const (
	Paths       = "paths"
	Beside      = "beside"
	JSWorkspace = "js-workspace"
	GoPackages  = "go-packages"
)

// Placeholders lists, per backend, the argv elements that run and also may use.
var Placeholders = map[string][]string{
	Paths:       {"{files}"},
	Beside:      {"{test}", "{tests}"},
	JSWorkspace: {"{dirs}", "{names}", "{filters}"},
	GoPackages:  {"{packages}"},
}

// Profile is a validated .code-intel.json.
type Profile struct {
	Version      int
	Base         string
	Ignore       []string
	FullTriggers []string
	Full         Full
	Rules        []Rule
}

// Full is the whole suite: what runs whenever the selection is unsure.
type Full struct {
	Build [][]string
	Run   [][]string
}

// Rule maps matching paths to a backend and its commands.
type Rule struct {
	Name         string
	Match        []string
	Backend      string
	PackageRoots []string
	Candidates   []string
	Requires     [][]string
	Build        [][]string
	Run          [][]string
	Also         [][]string
}

// Problem is one schema violation, located by JSON path.
type Problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (p Problem) String() string { return p.Path + ": " + p.Message }

// Load reads and validates the file. The raw bytes are returned because they
// are part of the pass-record key. A non-nil error means the file could not be
// read; schema violations come back as problems.
func Load(path string) (*Profile, []byte, []Problem, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	p, problems := Parse(data)
	return p, data, problems, nil
}

// Parse validates profile bytes. The profile is returned as far as it could be
// read even when there are problems, so doctor can still describe the rules;
// only a profile with no problems may be used to select tests.
func Parse(data []byte) (*Profile, []Problem) {
	c := &checker{}
	raw, err := decode(data, c)
	if err != nil {
		return nil, []Problem{{"$", "not valid JSON: " + err.Error()}}
	}
	top, ok := raw.(map[string]any)
	if !ok {
		return nil, []Problem{{"$", "must be a JSON object"}}
	}
	c.unknown("$", top, "version", "base", "ignore", "full_triggers", "full", "rules")
	p := &Profile{}

	if n, ok := top["version"].(json.Number); ok && n.String() == "1" {
		p.Version = 1
	} else {
		c.add("$.version", "must be the number 1")
	}
	if v, ok := top["base"]; ok {
		p.Base = c.str("$.base", v)
		if strings.HasPrefix(p.Base, "-") {
			c.add("$.base", "must be a git ref, not an option")
		}
	}
	if v, ok := top["ignore"]; ok {
		p.Ignore = c.patterns("$.ignore", v)
	}
	if v, ok := top["full_triggers"]; ok {
		p.FullTriggers = c.patterns("$.full_triggers", v)
	}

	if full, ok := top["full"].(map[string]any); ok {
		c.unknown("$.full", full, "build", "run")
		if v, ok := full["build"]; ok {
			p.Full.Build = c.commands("$.full.build", v, nil)
		}
		p.Full.Run = c.commands("$.full.run", full["run"], nil)
		if _, ok := full["run"].([]any); ok && len(p.Full.Run) == 0 {
			c.add("$.full.run", "needs at least one command: it is what runs when the selection is unsure")
		}
	} else {
		c.add("$.full", "is required and must be an object with a run list")
	}

	if rules, ok := top["rules"].([]any); ok {
		names := map[string]bool{}
		for i, v := range rules {
			p.Rules = append(p.Rules, c.rule(fmt.Sprintf("$.rules[%d]", i), v, names))
		}
	} else {
		c.add("$.rules", "is required and must be an array (it may be empty)")
	}
	return p, c.problems
}

type checker struct{ problems []Problem }

func (c *checker) add(path, format string, a ...any) {
	c.problems = append(c.problems, Problem{path, fmt.Sprintf(format, a...)})
}

func (c *checker) unknown(path string, m map[string]any, known ...string) {
	var extra []string
	for k := range m {
		if !contains(known, k) {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		c.add(path+"."+k, "unknown field (known fields: %s)", strings.Join(known, ", "))
	}
}

func (c *checker) str(path string, v any) string {
	s, ok := v.(string)
	if !ok || s == "" {
		c.add(path, "must be a non-empty string")
		return ""
	}
	return s
}

func (c *checker) strings(path string, v any) []string {
	list, ok := v.([]any)
	if !ok {
		c.add(path, "must be an array of strings")
		return nil
	}
	out := make([]string, 0, len(list))
	for i, item := range list {
		if s := c.str(fmt.Sprintf("%s[%d]", path, i), item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c *checker) patterns(path string, v any) []string {
	out := c.strings(path, v)
	for i, p := range out {
		if err := glob.Validate(p); err != nil {
			c.add(fmt.Sprintf("%s[%d]", path, i), "bad pattern %q: %v", p, err)
		}
	}
	return out
}

var (
	placeholderShape = regexp.MustCompile(`^\{[a-z_]+\}$`)
	placeholderToken = regexp.MustCompile(`\{[a-z_]+\}`)
)

// commands reads a list of argv arrays. An element that is exactly {word} must
// be one of the allowed placeholders, so a misspelt one is not passed through
// to the command as literal text. A {word} anywhere else inside an element
// ("--dir={dirs}") is refused too: only a whole element is ever expanded, so
// the command would receive the braces literally and could pass having
// tested nothing.
func (c *checker) commands(path string, v any, allowed []string) [][]string {
	list, ok := v.([]any)
	if !ok {
		c.add(path, "must be an array of commands, each an array of strings")
		return nil
	}
	out := make([][]string, 0, len(list))
	for i, item := range list {
		p := fmt.Sprintf("%s[%d]", path, i)
		argv, ok := item.([]any)
		if !ok || len(argv) == 0 {
			c.add(p, "must be a non-empty array of strings (an argv, never a shell string)")
			continue
		}
		cmd := c.strings(p, item)
		if len(cmd) != len(argv) {
			continue
		}
		for j, a := range cmd {
			switch {
			case placeholderShape.MatchString(a):
				if !contains(allowed, a) {
					c.add(fmt.Sprintf("%s[%d]", p, j), "unknown placeholder %s here (allowed: %s)", a, orNone(allowed))
				}
			case placeholderToken.MatchString(a):
				c.add(fmt.Sprintf("%s[%d]", p, j), "placeholder %s must be a whole argument; inside %q it would reach the command unexpanded (allowed here: %s)",
					placeholderToken.FindString(a), a, orNone(allowed))
			}
		}
		out = append(out, cmd)
	}
	return out
}

var templateVar = regexp.MustCompile(`\{[^{}]*\}`)

func (c *checker) rule(path string, v any, names map[string]bool) Rule {
	var r Rule
	m, ok := v.(map[string]any)
	if !ok {
		c.add(path, "must be an object")
		return r
	}
	c.unknown(path, m, "name", "match", "backend", "package_roots", "candidates", "requires", "build", "run", "also")

	r.Name = c.str(path+".name", m["name"])
	if r.Name != "" && names[r.Name] {
		c.add(path+".name", "duplicate rule name %q", r.Name)
	}
	names[r.Name] = true

	r.Match = c.patterns(path+".match", m["match"])
	if _, ok := m["match"].([]any); ok && len(r.Match) == 0 {
		c.add(path+".match", "needs at least one pattern")
	}

	r.Backend = c.str(path+".backend", m["backend"])
	allowed, known := Placeholders[r.Backend]
	if r.Backend != "" && !known {
		c.add(path+".backend", "unknown backend %q (known: %s, %s, %s, %s)", r.Backend, Paths, Beside, JSWorkspace, GoPackages)
	}

	if v, ok := m["requires"]; ok {
		r.Requires = c.commands(path+".requires", v, nil)
	}
	if v, ok := m["build"]; ok {
		r.Build = c.commands(path+".build", v, nil)
	}
	r.Run = c.commands(path+".run", m["run"], allowed)
	if _, ok := m["run"].([]any); ok && len(r.Run) == 0 {
		c.add(path+".run", "needs at least one command")
	}
	if v, ok := m["also"]; ok {
		r.Also = c.commands(path+".also", v, allowed)
	}

	if v, ok := m["package_roots"]; ok && r.Backend != JSWorkspace {
		c.add(path+".package_roots", "is only used by the %s backend", JSWorkspace)
	} else if r.Backend == JSWorkspace {
		r.PackageRoots = c.patterns(path+".package_roots", v)
		if _, ok := v.([]any); ok && len(r.PackageRoots) == 0 {
			c.add(path+".package_roots", "needs at least one pattern")
		}
	}

	if v, ok := m["candidates"]; ok && r.Backend != Beside {
		c.add(path+".candidates", "is only used by the %s backend", Beside)
	} else if r.Backend == Beside {
		r.Candidates = c.strings(path+".candidates", v)
		if _, ok := v.([]any); ok && len(r.Candidates) == 0 {
			c.add(path+".candidates", "needs at least one template")
		}
		for i, t := range r.Candidates {
			for _, name := range templateVar.FindAllString(t, -1) {
				if !contains([]string{"{dir}", "{base}", "{stem}", "{ext}"}, name) {
					c.add(fmt.Sprintf("%s.candidates[%d]", path, i), "unknown placeholder %s (allowed: {dir}, {base}, {stem}, {ext})", name)
				}
			}
		}
		for _, field := range []struct {
			name string
			cmds [][]string
		}{{"run", r.Run}, {"also", r.Also}} {
			for i, cmd := range field.cmds {
				if contains(cmd, "{test}") && contains(cmd, "{tests}") {
					c.add(fmt.Sprintf("%s.%s[%d]", path, field.name, i), "uses both {test} (once per test) and {tests} (all at once); pick one")
				}
			}
		}
	}
	return r
}

// decode reads JSON into maps, slices, strings, json.Number, bool and nil,
// reporting duplicate object keys, which encoding/json would silently merge.
func decode(data []byte, c *checker) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := readValue(dec, "$", c)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the profile object")
	}
	return v, nil
}

func readValue(dec *json.Decoder, path string, c *checker) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		m := map[string]any{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := keyTok.(string)
			child := path + "." + key
			if _, dup := m[key]; dup {
				c.add(child, "duplicate key")
			}
			if m[key], err = readValue(dec, child, c); err != nil {
				return nil, err
			}
		}
		_, err := dec.Token()
		return m, err
	case json.Delim('['):
		list := []any{}
		for i := 0; dec.More(); i++ {
			v, err := readValue(dec, fmt.Sprintf("%s[%d]", path, i), c)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	return tok, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}
