package profile

import (
	"reflect"
	"strings"
	"testing"
)

const valid = `{
  "version": 1,
  "base": "origin/main",
  "ignore": ["*.md", "000-docs/**", ".beads/**"],
  "full_triggers": ["package.json", "pnpm-lock.yaml", ".github/**"],
  "full": { "build": [["pnpm","-s","build"]], "run": [["pnpm","test"]] },
  "rules": [
    { "name": "workspace packages", "match": ["apps/**","packages/**"], "backend": "js-workspace",
      "package_roots": ["apps/*","packages/*"],
      "build": [["pnpm","-s","build"]],
      "run": [["pnpm","exec","vitest","run","--passWithNoTests","{dirs}"]],
      "also": [["pnpm","test:integration"]] },
    { "name": "scripts with a test beside them", "match": ["scripts/**"], "backend": "beside",
      "candidates": ["{dir}/test-{base}", "{dir}/{stem}.test{ext}"], "run": [["bash","{test}"]] },
    { "name": "plugin helper scripts", "match": ["plugin/**/scripts/**"], "backend": "paths",
      "requires": [["python3","--version"]], "run": [["bash","plugin/run-all.sh"]] },
    { "name": "go", "match": ["**/*.go"], "backend": "go-packages", "run": [["go","test","{packages}"]] }
  ]
}`

func TestParseValid(t *testing.T) {
	p, problems := Parse([]byte(valid))
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if p.Version != 1 || p.Base != "origin/main" || len(p.Rules) != 4 {
		t.Fatalf("unexpected profile: %+v", p)
	}
	ws := p.Rules[0]
	if ws.Backend != JSWorkspace || !reflect.DeepEqual(ws.PackageRoots, []string{"apps/*", "packages/*"}) {
		t.Errorf("workspace rule: %+v", ws)
	}
	if !reflect.DeepEqual(ws.Also, [][]string{{"pnpm", "test:integration"}}) {
		t.Errorf("also: %v", ws.Also)
	}
	if !reflect.DeepEqual(p.Rules[2].Requires, [][]string{{"python3", "--version"}}) {
		t.Errorf("requires: %v", p.Rules[2].Requires)
	}
}

func TestParseProblems(t *testing.T) {
	minimal := func(extra string) string {
		return `{"version":1,"full":{"run":[["t"]]},"rules":[` + extra + `]}`
	}
	cases := []struct {
		name, input, path, message string
	}{
		{"not json", `{"version": 1,`, "$", "not valid JSON"},
		{"not an object", `[1]`, "$", "must be a JSON object"},
		{"trailing data", `{"version":1,"full":{"run":[["t"]]},"rules":[]} {}`, "$", "unexpected data"},
		{"missing version", `{"full":{"run":[["t"]]},"rules":[]}`, "$.version", "must be the number 1"},
		{"wrong version", `{"version":2,"full":{"run":[["t"]]},"rules":[]}`, "$.version", "must be the number 1"},
		{"string version", `{"version":"1","full":{"run":[["t"]]},"rules":[]}`, "$.version", "must be the number 1"},
		{"unknown top-level field", `{"version":1,"full_trigers":["a"],"full":{"run":[["t"]]},"rules":[]}`, "$.full_trigers", "unknown field"},
		{"duplicate key", `{"version":1,"ignore":["a"],"ignore":["b"],"full":{"run":[["t"]]},"rules":[]}`, "$.ignore", "duplicate key"},
		{"base is an option", `{"version":1,"base":"--upload-pack=x","full":{"run":[["t"]]},"rules":[]}`, "$.base", "not an option"},
		{"empty base", `{"version":1,"base":"","full":{"run":[["t"]]},"rules":[]}`, "$.base", "non-empty string"},
		{"ignore not a list", `{"version":1,"ignore":"*.md","full":{"run":[["t"]]},"rules":[]}`, "$.ignore", "array of strings"},
		{"bad pattern", `{"version":1,"ignore":["docs/"],"full":{"run":[["t"]]},"rules":[]}`, "$.ignore[0]", "bad pattern"},
		{"brace pattern", `{"version":1,"full_triggers":["*.{ts,js}"],"full":{"run":[["t"]]},"rules":[]}`, "$.full_triggers[0]", "bad pattern"},
		{"missing full", `{"version":1,"rules":[]}`, "$.full", "is required"},
		{"missing full.run", `{"version":1,"full":{},"rules":[]}`, "$.full.run", "array of commands"},
		{"empty full.run", `{"version":1,"full":{"run":[]},"rules":[]}`, "$.full.run", "at least one command"},
		{"unknown full field", `{"version":1,"full":{"run":[["t"]],"test":[["t"]]},"rules":[]}`, "$.full.test", "unknown field"},
		{"shell string command", `{"version":1,"full":{"run":["pnpm test"]},"rules":[]}`, "$.full.run[0]", "never a shell string"},
		{"empty command", `{"version":1,"full":{"run":[[]]},"rules":[]}`, "$.full.run[0]", "non-empty array"},
		{"empty argv element", `{"version":1,"full":{"run":[["pnpm",""]]},"rules":[]}`, "$.full.run[0][1]", "non-empty string"},
		{"non-string argv element", `{"version":1,"full":{"run":[["pnpm",1]]},"rules":[]}`, "$.full.run[0][1]", "non-empty string"},
		{"placeholder in full", `{"version":1,"full":{"run":[["t","{files}"]]},"rules":[]}`, "$.full.run[0][1]", "unknown placeholder {files}"},
		{"missing rules", `{"version":1,"full":{"run":[["t"]]}}`, "$.rules", "is required"},
		{"rule not an object", minimal(`"x"`), "$.rules[0]", "must be an object"},
		{"rule without name", minimal(`{"match":["a"],"backend":"paths","run":[["t"]]}`), "$.rules[0].name", "non-empty string"},
		{"duplicate rule name", minimal(`{"name":"a","match":["a"],"backend":"paths","run":[["t"]]},{"name":"a","match":["b"],"backend":"paths","run":[["t"]]}`), "$.rules[1].name", "duplicate rule name"},
		{"rule without match", minimal(`{"name":"a","backend":"paths","run":[["t"]]}`), "$.rules[0].match", "array of strings"},
		{"rule with empty match", minimal(`{"name":"a","match":[],"backend":"paths","run":[["t"]]}`), "$.rules[0].match", "at least one pattern"},
		{"unknown backend", minimal(`{"name":"a","match":["a"],"backend":"pathz","run":[["t"]]}`), "$.rules[0].backend", "unknown backend"},
		{"missing backend", minimal(`{"name":"a","match":["a"],"run":[["t"]]}`), "$.rules[0].backend", "non-empty string"},
		{"unknown rule field", minimal(`{"name":"a","match":["a"],"backend":"paths","run":[["t"]],"require":[["x"]]}`), "$.rules[0].require", "unknown field"},
		{"rule without run", minimal(`{"name":"a","match":["a"],"backend":"paths"}`), "$.rules[0].run", "array of commands"},
		{"rule with empty run", minimal(`{"name":"a","match":["a"],"backend":"paths","run":[]}`), "$.rules[0].run", "at least one command"},
		{"misspelt placeholder", minimal(`{"name":"a","match":["a"],"backend":"paths","run":[["t","{file}"]]}`), "$.rules[0].run[0][1]", "unknown placeholder {file}"},
		{"placeholder of another backend", minimal(`{"name":"a","match":["a"],"backend":"go-packages","run":[["t","{dirs}"]]}`), "$.rules[0].run[0][1]", "unknown placeholder {dirs}"},
		{"placeholder in build", minimal(`{"name":"a","match":["a"],"backend":"paths","build":[["b","{files}"]],"run":[["t"]]}`), "$.rules[0].build[0][1]", "unknown placeholder"},
		{"placeholder in requires", minimal(`{"name":"a","match":["a"],"backend":"paths","requires":[["b","{files}"]],"run":[["t"]]}`), "$.rules[0].requires[0][1]", "unknown placeholder"},
		{"workspace without roots", minimal(`{"name":"a","match":["a/**"],"backend":"js-workspace","run":[["t"]]}`), "$.rules[0].package_roots", "array of strings"},
		{"workspace with empty roots", minimal(`{"name":"a","match":["a/**"],"backend":"js-workspace","package_roots":[],"run":[["t"]]}`), "$.rules[0].package_roots", "at least one pattern"},
		{"roots on another backend", minimal(`{"name":"a","match":["a"],"backend":"paths","package_roots":["a/*"],"run":[["t"]]}`), "$.rules[0].package_roots", "only used by the js-workspace backend"},
		{"beside without candidates", minimal(`{"name":"a","match":["a"],"backend":"beside","run":[["t","{test}"]]}`), "$.rules[0].candidates", "array of strings"},
		{"candidates on another backend", minimal(`{"name":"a","match":["a"],"backend":"paths","candidates":["{dir}/x"],"run":[["t"]]}`), "$.rules[0].candidates", "only used by the beside backend"},
		{"bad candidate placeholder", minimal(`{"name":"a","match":["a"],"backend":"beside","candidates":["{dir}/{name}.test"],"run":[["t","{test}"]]}`), "$.rules[0].candidates[0]", "unknown placeholder {name}"},
		{"test and tests together", minimal(`{"name":"a","match":["a"],"backend":"beside","candidates":["{dir}/x"],"run":[["t","{test}","{tests}"]]}`), "$.rules[0].run[0]", "pick one"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, problems := Parse([]byte(c.input))
			for _, p := range problems {
				if p.Path == c.path && strings.Contains(p.Message, c.message) {
					return
				}
			}
			t.Errorf("want a problem at %s containing %q, got %v", c.path, c.message, problems)
		})
	}
}

func TestParseCollectsEveryProblem(t *testing.T) {
	_, problems := Parse([]byte(`{"version":3,"extra":1,"full":{"run":[]},"rules":[{"name":"a","match":["a/"],"backend":"nope","run":[["t"]]}]}`))
	if len(problems) < 5 {
		t.Errorf("want at least 5 problems reported together, got %d: %v", len(problems), problems)
	}
}

func TestMarshalRoundTrips(t *testing.T) {
	p, problems := Parse([]byte(valid))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	out := p.Marshal()
	again, problems := Parse(out)
	if len(problems) != 0 {
		t.Fatalf("marshalled profile is not valid: %v\n%s", problems, out)
	}
	if !reflect.DeepEqual(p, again) {
		t.Errorf("round trip changed the profile:\n%+v\n%+v", p, again)
	}
	if !strings.HasSuffix(string(out), "}\n") || strings.Contains(string(out), "\t") {
		t.Errorf("want two-space JSON with a trailing newline:\n%s", out)
	}
	empty := &Profile{Version: 1, Full: Full{Run: [][]string{{"go", "test", "./..."}}}}
	if _, problems := Parse(empty.Marshal()); len(problems) != 0 {
		t.Errorf("profile without rules is not valid: %v\n%s", problems, empty.Marshal())
	}
}

func TestEmbeddedPlaceholdersAreRefused(t *testing.T) {
	rule := func(backend, extra, arg string) string {
		argJSON := `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"`
		return `{"version":1,"full":{"run":[["t"]]},"rules":[{"name":"a","match":["a/**"],"backend":"` + backend + `"` + extra + `,"run":[["t",` + argJSON + `]]}]}`
	}
	ws := `,"package_roots":["a/*"]`
	for _, c := range []struct{ name, input, path, message string }{
		{"--dir={dirs}", rule("js-workspace", ws, "--dir={dirs}"), "$.rules[0].run[0][1]", "{dirs} must be a whole argument"},
		{"a prefix", rule("paths", "", "x{files}"), "$.rules[0].run[0][1]", "{files} must be a whole argument"},
		{"two placeholders", rule("js-workspace", ws, "{dirs}{names}"), "$.rules[0].run[0][1]", "must be a whole argument"},
		{"an unknown one inside an argument", rule("paths", "", "--out={outdir}"), "$.rules[0].run[0][1]", "{outdir}"},
		{"in full", `{"version":1,"full":{"run":[["t","--only={files}"]]},"rules":[]}`, "$.full.run[0][1]", "{files}"},
		{"in build", `{"version":1,"full":{"run":[["t"]]},"rules":[{"name":"a","match":["a"],"backend":"paths","build":[["b","-p={files}"]],"run":[["t"]]}]}`, "$.rules[0].build[0][1]", "{files}"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, problems := Parse([]byte(c.input))
			for _, p := range problems {
				if p.Path == c.path && strings.Contains(p.Message, c.message) {
					return
				}
			}
			t.Errorf("want a problem at %s containing %q, got %v", c.path, c.message, problems)
		})
	}
	// Braces that are not a {word} token stay allowed: a Go template, JSON.
	for _, arg := range []string{"-f={{.ImportPath}}", `{"a":1}`, "{}", "{A}", "x{1}"} {
		if _, problems := Parse([]byte(rule("paths", "", arg))); len(problems) != 0 {
			t.Errorf("%q: %v", arg, problems)
		}
	}
}
