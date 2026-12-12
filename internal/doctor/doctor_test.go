package doctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/jeremylongshore/code-intel/internal/testhelper"
	"github.com/jeremylongshore/code-intel/internal/wiring"
)

func TestMain(m *testing.M) { testhelper.Main(m) }

func found(string) (string, error)   { return "/stub/go", nil }
func missing(string) (string, error) { return "", errors.New("not found") }

func profileJSON(t *testing.T, requires []string) string {
	t.Helper()
	return testhelper.JSON(t, map[string]any{
		"version": 1,
		"full":    map[string]any{"run": [][]string{{"all"}}},
		"rules": []any{
			map[string]any{"name": "ws", "match": []string{"packages/**"}, "backend": "js-workspace",
				"package_roots": []string{"packages/*"}, "run": [][]string{{"t", "{dirs}"}}},
			map[string]any{"name": "go", "match": []string{"**/*.go"}, "backend": "go-packages", "run": [][]string{{"go", "test", "{packages}"}}},
			map[string]any{"name": "probed", "match": []string{"plugin/**"}, "backend": "paths",
				"requires": [][]string{requires}, "run": [][]string{{"t"}}},
		},
	})
}

func healthy(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		".code-intel.json":        profileJSON(t, testhelper.Cmd("exit", "0")),
		"packages/a/package.json": `{"name":"a"}`,
		".githooks/pre-push":      "#!/bin/sh\n\n" + wiring.HookBlock,
		"CLAUDE.md":               wiring.UpsertDocs("# CLAUDE.md\n"),
		"AGENTS.md":               "# Agents\n",
	}
}

func examine(t *testing.T, dir string, lookPath func(string) (string, error), args ...string) (int, string, Report) {
	t.Helper()
	var out bytes.Buffer
	o := Options{Args: args, Dir: dir, Env: testhelper.Env(t), Stdout: &out, Stderr: &out, Version: "v-test", LookPath: lookPath}
	return Run(o), out.String(), Examine(o)
}

func rule(r Report, name string) Rule {
	for _, x := range r.Rules {
		if x.Name == name {
			return x
		}
	}
	return Rule{}
}

func TestHealthy(t *testing.T) {
	dir := testhelper.Repo(t, healthy(t))
	testhelper.Git(t, dir, "config", "core.hooksPath", ".githooks")
	code, out, r := examine(t, dir, found)
	if code != 0 || !r.OK || !r.ProfileFound || !r.ProfileValid || len(r.Problems) != 0 || len(r.Rules) != 3 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, x := range r.Rules {
		if !x.Usable {
			t.Errorf("rule %s should be usable: %+v", x.Name, x.Checks)
		}
	}
	if !r.HookWired || !strings.Contains(r.HookDetail, ".githooks/pre-push runs the check") {
		t.Errorf("hook: %v %q", r.HookWired, r.HookDetail)
	}
	if !reflect.DeepEqual(r.DocsBlock, map[string]bool{"CLAUDE.md": true, "AGENTS.md": false}) {
		t.Errorf("docs_block = %v", r.DocsBlock)
	}
	for _, want := range []string{"code-intel v-test", "is valid", `ok   rule "ws" (js-workspace)`, "go on PATH: /stub/go", "result: the profile is valid and every rule is usable"} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q\n%s", want, out)
		}
	}

	// The same answers from a subdirectory.
	code, _, sub := examine(t, filepath.Join(dir, "packages", "a"), found)
	if code != 0 || !reflect.DeepEqual(sub, r) {
		t.Errorf("from a subdirectory: exit %d\n%+v\n%+v", code, sub, r)
	}
}

func TestUnhealthy(t *testing.T) {
	t.Run("no profile", func(t *testing.T) {
		dir := testhelper.Repo(t, map[string]string{"go.mod": "module m\n"})
		code, out, r := examine(t, dir, found)
		if code != 1 || r.OK || r.ProfileFound || r.ProfileValid || len(r.Problems) != 1 || !strings.Contains(out, "not found; run: code-intel init") {
			t.Errorf("exit %d\n%s", code, out)
		}
	})
	t.Run("invalid profile lists every problem with its path", func(t *testing.T) {
		files := healthy(t)
		files[".code-intel.json"] = `{"version":2,"typo":1,"full":{"run":[["all"]]},"rules":[{"name":"x","match":["a/"],"backend":"nope","run":[["t"]]}]}`
		code, out, r := examine(t, testhelper.Repo(t, files), found)
		if code != 1 || r.OK || !r.ProfileFound || r.ProfileValid {
			t.Fatalf("exit %d\n%s", code, out)
		}
		var paths []string
		for _, p := range r.Problems {
			paths = append(paths, p.Path)
			if !strings.Contains(out, p.Path+": "+p.Message) {
				t.Errorf("problem not printed: %s", p)
			}
		}
		sort.Strings(paths)
		if want := []string{"$.rules[0].backend", "$.rules[0].match[0]", "$.typo", "$.version"}; !reflect.DeepEqual(paths, want) {
			t.Errorf("problem paths %v, want %v", paths, want)
		}
		if x := rule(r, "x"); x.Usable || x.Checks[0].Name != "backend" || x.Checks[0].OK {
			t.Errorf("an unknown backend makes the rule unusable: %+v", x)
		}
	})
	t.Run("package root with no packages", func(t *testing.T) {
		files := healthy(t)
		delete(files, "packages/a/package.json")
		files["packages/a/index.ts"] = "export {}\n"
		code, _, r := examine(t, testhelper.Repo(t, files), found)
		if x := rule(r, "ws"); code != 1 || r.OK || x.Usable || !r.ProfileValid {
			t.Errorf("exit %d, rule %+v", code, x)
		}
	})
	t.Run("go not on PATH", func(t *testing.T) {
		code, out, r := examine(t, testhelper.Repo(t, healthy(t)), missing)
		if x := rule(r, "go"); code != 1 || x.Usable || !rule(r, "ws").Usable || !strings.Contains(out, `FAIL rule "go" (go-packages)`) {
			t.Errorf("exit %d\n%s", code, out)
		}
	})
	t.Run("failing requires probe", func(t *testing.T) {
		files := healthy(t)
		files[".code-intel.json"] = profileJSON(t, testhelper.Cmd("exit", "1"))
		code, _, r := examine(t, testhelper.Repo(t, files), found)
		if x := rule(r, "probed"); code != 1 || x.Usable || !rule(r, "go").Usable {
			t.Errorf("exit %d, rule %+v", code, x)
		}
	})
	t.Run("missing requires executable", func(t *testing.T) {
		files := healthy(t)
		files[".code-intel.json"] = profileJSON(t, []string{"code-intel-no-such-command"})
		if code, _, r := examine(t, testhelper.Repo(t, files), found); code != 1 || rule(r, "probed").Usable {
			t.Errorf("exit %d", code)
		}
	})
	t.Run("unknown argument", func(t *testing.T) {
		if code, _, _ := examine(t, t.TempDir(), found, "--bogus"); code != 2 {
			t.Errorf("exit %d, want 2", code)
		}
	})
}

func TestWiringIsReportedButDoesNotFail(t *testing.T) {
	t.Run(".githooks without core.hooksPath is not wired", func(t *testing.T) {
		code, _, r := examine(t, testhelper.Repo(t, healthy(t)), found)
		if code != 0 || r.HookWired || !strings.Contains(r.HookDetail, "git config core.hooksPath .githooks") {
			t.Errorf("exit %d, hook %v %q", code, r.HookWired, r.HookDetail)
		}
	})
	t.Run("husky", func(t *testing.T) {
		files := healthy(t)
		delete(files, ".githooks/pre-push")
		files[".husky/pre-push"] = wiring.HookBlock + "\nnpm run lint\n"
		if _, _, r := examine(t, testhelper.Repo(t, files), found); !r.HookWired || !strings.Contains(r.HookDetail, ".husky/pre-push") {
			t.Errorf("hook %v %q", r.HookWired, r.HookDetail)
		}
	})
	t.Run("husky hook that does not run the check", func(t *testing.T) {
		files := healthy(t)
		delete(files, ".githooks/pre-push")
		files[".husky/pre-push"] = "npm run lint\n"
		if _, _, r := examine(t, testhelper.Repo(t, files), found); r.HookWired {
			t.Errorf("hook %v %q", r.HookWired, r.HookDetail)
		}
	})
	t.Run("lefthook", func(t *testing.T) {
		files := healthy(t)
		delete(files, ".githooks/pre-push")
		files["lefthook.yml"] = "pre-push:\n  commands:\n    code-intel:\n      run: code-intel changed\n"
		if _, _, r := examine(t, testhelper.Repo(t, files), found); !r.HookWired || !strings.Contains(r.HookDetail, "lefthook.yml") {
			t.Errorf("hook %v %q", r.HookWired, r.HookDetail)
		}
	})
	t.Run("no documentation files", func(t *testing.T) {
		files := healthy(t)
		delete(files, "CLAUDE.md")
		delete(files, "AGENTS.md")
		if _, _, r := examine(t, testhelper.Repo(t, files), found); len(r.DocsBlock) != 0 {
			t.Errorf("docs_block = %v", r.DocsBlock)
		}
	})
}

func TestJSONShape(t *testing.T) {
	files := healthy(t)
	files[".code-intel.json"] = profileJSON(t, testhelper.Cmd("exit", "1"))
	code, out, _ := examine(t, testhelper.Repo(t, files), found, "--json")
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("--json must print exactly one JSON object: %v\n%s", err, out)
	}
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"docs_block", "hook_detail", "hook_wired", "ok", "problems", "profile_found", "profile_path", "profile_valid", "root", "rules", "version"}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("fields %v\nwant   %v", keys, want)
	}
	if got["version"] != "v-test" || got["profile_valid"] != true || got["hook_wired"] != false || got["ok"] != false {
		t.Errorf("values: %v", got)
	}
	if problems, ok := got["problems"].([]any); !ok || len(problems) != 0 {
		t.Errorf("problems must be an array, empty here: %v", got["problems"])
	}
	rules := got["rules"].([]any)
	last := rules[len(rules)-1].(map[string]any)
	if len(rules) != 3 || last["name"] != "probed" || last["backend"] != "paths" || last["usable"] != false {
		t.Errorf("rules: %v", rules)
	}
	check := last["checks"].([]any)[1].(map[string]any)
	if check["ok"] != false || !strings.HasPrefix(check["name"].(string), "requires ") || check["detail"] == "" {
		t.Errorf("check: %v", check)
	}
	if docs := got["docs_block"].(map[string]any); docs["CLAUDE.md"] != true || docs["AGENTS.md"] != false {
		t.Errorf("docs_block: %v", docs)
	}

	// Without a profile the arrays are still arrays, not null.
	_, out, _ = examine(t, t.TempDir(), found, "--json")
	if !strings.Contains(out, `"rules": []`) || !strings.Contains(out, `"profile_found": false`) || !strings.Contains(out, `"docs_block": {}`) {
		t.Errorf("empty report shape:\n%s", out)
	}
}

func TestHookMustRunTheBlockFirst(t *testing.T) {
	cases := []struct {
		name  string
		hook  string
		wired bool
		want  string
	}{
		{"block first", "#!/bin/sh\n# a comment\n" + wiring.HookBlock + "\nnpm run lint\n", true, "runs the check first"},
		{"block after an exec line is dead code", "#!/bin/sh\nexec lefthook run pre-push\n\n" + wiring.HookBlock, false, "not the first command"},
		{"block after other commands", "#!/bin/sh\nnpm run lint\n" + wiring.HookBlock, false, "not the first command"},
		{"a mention is not the block", "#!/bin/sh\n# code-intel changed is run elsewhere\nnpm test\n", false, "no code-intel block"},
		{"a non-shell hook cannot run the block", "#!/usr/bin/env python3\n" + wiring.HookBlock, false, "not a POSIX shell"},
		{"an outdated block", "#!/bin/sh\n" + wiring.HookBegin + "\ncode-intel changed\n" + wiring.HookEnd + "\n", false, "not the current one"},
		{"unbalanced markers", "#!/bin/sh\n" + wiring.HookBegin + "\n", false, "markers"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := healthy(t)
			delete(files, ".githooks/pre-push")
			files[".husky/pre-push"] = c.hook
			_, _, r := examine(t, testhelper.Repo(t, files), found)
			if r.HookWired != c.wired || !strings.Contains(r.HookDetail, c.want) {
				t.Errorf("hook_wired %v, detail %q; want %v and %q", r.HookWired, r.HookDetail, c.wired, c.want)
			}
		})
	}
}
