package changed

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jeremylongshore/code-intel/internal/gitx"
	"github.com/jeremylongshore/code-intel/internal/testhelper"
)

func TestMain(m *testing.M) { testhelper.Main(m) }

// fixture is a committed workspace repository whose profile runs stand-in
// commands that write to a log outside the repository.
type fixture struct {
	t   *testing.T
	dir string
	log string
	env []string
}

func profileFor(log string) map[string]any {
	h := testhelper.Cmd
	return map[string]any{
		"version":       1,
		"ignore":        []string{"*.md", "docs/**"},
		"full_triggers": []string{"pnpm-lock.yaml", ".code-intel.json"},
		"full": map[string]any{
			"build": [][]string{h("append", log, "full-build")},
			"run":   [][]string{h("append", log, "full-test")},
		},
		"rules": []any{
			map[string]any{
				"name": "workspace packages", "match": []string{"apps/**", "packages/**"}, "backend": "js-workspace",
				"package_roots": []string{"apps/*", "packages/*"},
				"build":         [][]string{h("append", log, "build")},
				"run":           [][]string{h("args", log, "test", "{dirs}")},
				"also":          [][]string{h("append", log, "integration")},
			},
			map[string]any{
				"name": "scripts", "match": []string{"scripts/**"}, "backend": "beside",
				"candidates": []string{"{dir}/test-{base}", "{dir}/{stem}.test{ext}"},
				"run":        [][]string{h("args", log, "script", "{test}")},
			},
			map[string]any{
				"name": "plugin", "match": []string{"plugin/**"}, "backend": "paths",
				"requires": [][]string{h("exit", "0")},
				"run":      [][]string{h("append", log, "plugin")},
			},
		},
	}
}

func newFixture(t *testing.T, edit func(profile map[string]any)) *fixture {
	t.Helper()
	log := filepath.Join(testhelper.TempDir(t), "log")
	prof := profileFor(log)
	if edit != nil {
		edit(prof)
	}
	dir := testhelper.Repo(t, map[string]string{
		".code-intel.json":             testhelper.JSON(t, prof),
		"pnpm-lock.yaml":               "lock\n",
		"README.md":                    "readme\n",
		"docs/guide.txt":               "guide\n",
		"notes.txt":                    "not covered by any rule\n",
		"packages/schema/package.json": `{"name":"@x/schema"}`,
		"packages/schema/src/index.ts": "export {}\n",
		"packages/store/package.json":  `{"name":"@x/store","dependencies":{"@x/schema":"workspace:*"}}`,
		"packages/store/src/index.ts":  "export {}\n",
		"apps/api/package.json":        `{"name":"@x/api","dependencies":{"@x/store":"workspace:*"}}`,
		"apps/api/src/server.ts":       "export {}\n",
		"apps/solo/package.json":       `{"name":"@x/solo"}`,
		"apps/solo/src/a.ts":           "export {}\n",
		"scripts/foo.sh":               "foo\n",
		"scripts/test-foo.sh":          "test foo\n",
		"scripts/lonely.sh":            "lonely\n",
		"plugin/tool.py":               "tool\n",
	})
	return &fixture{t: t, dir: dir, log: log, env: testhelper.Env(t)}
}

func (f *fixture) write(name, content string) {
	f.t.Helper()
	testhelper.Write(f.t, f.dir, map[string]string{name: content})
}

func (f *fixture) runIn(dir string, env []string, args ...string) (int, string) {
	f.t.Helper()
	var out bytes.Buffer
	code := Run(Options{Args: args, Dir: dir, Env: env, Stdout: &out, Stderr: &out, Version: "test"})
	return code, out.String()
}

// run measures changes against the fixture commit.
func (f *fixture) run(args ...string) (int, string) {
	f.t.Helper()
	return f.runIn(f.dir, f.env, append([]string{"--base", "HEAD"}, args...)...)
}

func (f *fixture) logged() []string { return testhelper.Lines(f.t, f.log) }

// field returns the values of every "check-changed: <label> ..." line.
func field(out, label string) []string {
	var values []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "check-changed: "+label); ok {
			values = append(values, strings.TrimSpace(rest))
		}
	}
	return values
}

func (f *fixture) expect(out, verdict, detail string) {
	f.t.Helper()
	got := field(out, "verdict:")
	if len(got) != 1 || got[0] != verdict {
		f.t.Fatalf("verdict = %v, want %s\n%s", got, verdict, out)
	}
	label := "reason:"
	if verdict == "narrowed" {
		label = "rule:"
	}
	if values := field(out, label); len(values) != 1 || values[0] != detail {
		f.t.Fatalf("%s %q, want %q\n%s", label, values, detail, out)
	}
}

func TestSelection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		change  func(f *fixture)
		verdict string
		detail  string
	}{
		{"a leaf package selects only itself", func(f *fixture) { f.write("apps/api/src/server.ts", "changed\n") },
			"narrowed", "workspace packages: apps/api"},
		{"a shared package selects every dependent", func(f *fixture) { f.write("packages/schema/src/index.ts", "changed\n") },
			"narrowed", "workspace packages: apps/api packages/schema packages/store"},
		{"an untracked file counts", func(f *fixture) { f.write("apps/solo/src/new.ts", "new\n") },
			"narrowed", "workspace packages: apps/solo"},
		{"a staged file counts", func(f *fixture) {
			f.write("apps/solo/src/a.ts", "staged\n")
			testhelper.Git(f.t, f.dir, "add", "-A")
		}, "narrowed", "workspace packages: apps/solo"},
		{"a committed change counts against an older base", func(f *fixture) {
			f.write("apps/solo/src/a.ts", "committed\n")
			testhelper.Git(f.t, f.dir, "tag", "start")
			testhelper.Git(f.t, f.dir, "commit", "-q", "-am", "change")
			f.env = append(f.env, "CODE_INTEL_BASE=start")
		}, "narrowed", "workspace packages: apps/solo"},
		{"a trigger file means the full suite even beside a leaf change", func(f *fixture) {
			f.write("apps/api/src/server.ts", "changed\n")
			f.write("pnpm-lock.yaml", "changed\n")
		}, "full", "pnpm-lock.yaml can affect any test"},
		{"an unmatched file means the full suite", func(f *fixture) { f.write("notes.txt", "changed\n") },
			"full", "notes.txt is not covered by any rule"},
		{"a removed package directory means the full suite", func(f *fixture) {
			if err := os.RemoveAll(filepath.Join(f.dir, "packages", "store")); err != nil {
				f.t.Fatal(err)
			}
		}, "full", "packages/store has no package.json (a package was added or removed)"},
		{"documentation only needs no tests", func(f *fixture) {
			f.write("README.md", "changed\n")
			f.write("docs/guide.txt", "changed\n")
		}, "none", "2 changed path(s), none can change a test result"},
		{"no change needs no tests", func(f *fixture) {}, "none", "0 changed path(s), none can change a test result"},
		{"a script selects the test beside it", func(f *fixture) { f.write("scripts/foo.sh", "changed\n") },
			"narrowed", "scripts: scripts/test-foo.sh"},
		{"a script with no test beside it means the full suite", func(f *fixture) { f.write("scripts/lonely.sh", "changed\n") },
			"full", "scripts/lonely.sh has no test beside it"},
		{"a file moved into an ignored directory still reaches the rules through its old path", func(f *fixture) {
			testhelper.Git(f.t, f.dir, "mv", "apps/solo/src/a.ts", "docs/a.ts")
		}, "narrowed", "workspace packages: apps/solo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			c.change(f)
			env := f.env
			args := []string{"--print"}
			if !strings.Contains(strings.Join(env, "\n"), "CODE_INTEL_BASE=") {
				args = append(args, "--base", "HEAD")
			}
			code, out := f.runIn(f.dir, env, args...)
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, out)
			}
			f.expect(out, c.verdict, c.detail)
		})
	}
}

func TestFailingRequiresMeansFull(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(p map[string]any) {
		p["rules"].([]any)[2].(map[string]any)["requires"] = [][]string{testhelper.Cmd("exit", "1")}
	})
	f.write("plugin/tool.py", "changed\n")
	code, out := f.run("--print")
	if code != 0 || field(out, "verdict:")[0] != "full" || !strings.HasPrefix(field(out, "reason:")[0], "rule plugin: ") || !strings.HasSuffix(field(out, "reason:")[0], " failed") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if len(field(out, "probe:")) != 1 {
		t.Errorf("the probe must be announced before it runs\n%s", out)
	}

	missing := newFixture(t, func(p map[string]any) {
		p["rules"].([]any)[2].(map[string]any)["requires"] = [][]string{{"code-intel-no-such-command"}}
	})
	missing.write("plugin/tool.py", "changed\n")
	_, out = missing.run("--print")
	missing.expect(out, "full", "rule plugin: code-intel-no-such-command failed")
}

func TestGitFailuresMeanFull(t *testing.T) {
	t.Parallel()
	t.Run("no merge base", func(t *testing.T) {
		f := newFixture(t, nil)
		f.write("README.md", "changed\n")
		code, out := f.runIn(f.dir, f.env, "--print", "--base", "no-such-ref")
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		f.expect(out, "full", "cannot find a merge base with no-such-ref")
	})
	t.Run("default base is origin/main", func(t *testing.T) {
		f := newFixture(t, nil)
		_, out := f.runIn(f.dir, f.env, "--print")
		f.expect(out, "full", "cannot find a merge base with origin/main")
	})
	t.Run("git diff fails", func(t *testing.T) {
		f := newFixture(t, nil)
		f.write("README.md", "would be none if the failure were swallowed\n")
		testhelper.Git(t, f.dir, "config", "diff.orderFile", filepath.Join(f.dir, "no-such-order-file"))
		code, out := f.run("--print")
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		reason := field(out, "reason:")
		if field(out, "verdict:")[0] != "full" || len(reason) != 1 || !strings.HasPrefix(reason[0], "git could not list the changed files: ") {
			t.Fatalf("a failed git diff must mean the full suite\n%s", out)
		}
		if strings.TrimPrefix(reason[0], "git could not list the changed files: ") == "" {
			t.Errorf("the reason must carry git's own message\n%s", out)
		}
	})
}

func TestBasePrecedence(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(p map[string]any) { p["base"] = "profile-ref" })
	_, out := f.runIn(f.dir, f.env, "--print")
	f.expect(out, "full", "cannot find a merge base with profile-ref")
	env := append(f.env, "CODE_INTEL_BASE=env-ref")
	_, out = f.runIn(f.dir, env, "--print")
	f.expect(out, "full", "cannot find a merge base with env-ref")
	_, out = f.runIn(f.dir, env, "--print", "--base=flag-ref")
	f.expect(out, "full", "cannot find a merge base with flag-ref")
}

func TestExplicitFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	code, out := f.runIn(f.dir, f.env, "--files", "packages/store/src/index.ts", "./apps/solo/x.ts")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	f.expect(out, "narrowed", "workspace packages: apps/api apps/solo packages/store")
	if len(f.logged()) != 0 {
		t.Errorf("--files implies --print, but commands ran: %v", f.logged())
	}
	for _, bad := range []string{"../outside.ts", f.dir, ""} {
		if code, out := f.runIn(f.dir, f.env, "--files", bad); code != 2 {
			t.Errorf("--files %q: exit %d, want 2\n%s", bad, code, out)
		}
	}
}

func TestWorksFromASubdirectory(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.write("apps/api/src/server.ts", "changed\n")
	sub := filepath.Join(f.dir, "apps", "api", "src")
	_, fromRoot := f.run("--print")
	code, fromSub := f.runIn(sub, f.env, "--base", "HEAD", "--print")
	if code != 0 || fromSub != fromRoot {
		t.Errorf("exit %d; output differs from a subdirectory:\n%s\nfrom the root:\n%s", code, fromSub, fromRoot)
	}
	f.expect(fromSub, "narrowed", "workspace packages: apps/api")

	// --files paths are relative to the repository root, not to the subdirectory.
	_, out := f.runIn(sub, f.env, "--files", "scripts/foo.sh")
	f.expect(out, "narrowed", "scripts: scripts/test-foo.sh")

	// A real run from a subdirectory starts the commands in the root and
	// keeps its records in the repository's git directory.
	if code, out := f.runIn(sub, f.env, "--base", "HEAD"); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	want := []string{"build", "test apps/api/", "integration"}
	if !reflect.DeepEqual(f.logged(), want) {
		t.Errorf("ran %v, want %v", f.logged(), want)
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git", "check-changed.log")); err != nil {
		t.Errorf("the run log is missing: %v", err)
	}

	// So is a relative --profile.
	f.write("alt/profile.json", `{"version":1,"full":{"run":[["x"]]},"rules":[]}`)
	_, out = f.runIn(sub, f.env, "--profile", "alt/profile.json", "--files", "apps/api/src/server.ts")
	f.expect(out, "full", "apps/api/src/server.ts is not covered by any rule")

	for _, dir := range []string{sub, t.TempDir()} {
		if code, out := f.runIn(dir, f.env, "--help"); code != 0 || !strings.HasPrefix(out, "usage: code-intel changed") {
			t.Errorf("--help in %s: exit %d\n%s", dir, code, out)
		}
	}
}

func TestUsageAndProfileErrors(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	if code, out := f.runIn(f.dir, f.env, "--bogus"); code != 2 || !strings.Contains(out, "unknown argument: --bogus") {
		t.Errorf("unknown argument: exit %d\n%s", code, out)
	}
	if code, _ := f.runIn(f.dir, f.env, "--base"); code != 2 {
		t.Errorf("--base without a value: exit %d, want 2", code)
	}
	if code, out := f.runIn(t.TempDir(), f.env, "--print"); code != 2 || !strings.Contains(out, "not inside a git repository") {
		t.Errorf("outside a repository: exit %d\n%s", code, out)
	}
	if code, out := f.runIn(f.dir, f.env, "--print", "--profile", "missing.json"); code != 2 || !strings.Contains(out, "no profile at") {
		t.Errorf("missing profile: exit %d\n%s", code, out)
	}
	f.write(".code-intel.json", `{"version":1,"full_trigers":["x"],"full":{"run":[["t"]]},"rules":[]}`)
	code, out := f.run()
	if code != 2 || !strings.Contains(out, "$.full_trigers: unknown field") || len(f.logged()) != 0 {
		t.Errorf("an invalid profile must stop the run: exit %d, ran %v\n%s", code, f.logged(), out)
	}
	other := filepath.Join(testhelper.TempDir(t), "other.json")
	testhelper.Write(t, filepath.Dir(other), map[string]string{"other.json": `{"version":1,"full":{"run":[["x"]]},"rules":[]}`})
	_, out = f.run("--print", "--profile", other)
	f.expect(out, "full", ".code-intel.json is not covered by any rule")
}

func goFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	log := filepath.Join(testhelper.TempDir(t), "log")
	h := testhelper.Cmd
	dir := testhelper.Repo(t, map[string]string{
		".code-intel.json": testhelper.JSON(t, map[string]any{
			"version": 1,
			"full":    map[string]any{"run": [][]string{h("append", log, "full-test")}},
			"rules": []any{map[string]any{
				"name": "go", "match": []string{"**/*.go"}, "backend": "go-packages",
				"run": [][]string{h("args", log, "go-test", "{packages}")},
			}},
		}),
		"go.mod":     "module m\n",
		"main.go":    "package main\n",
		"core/a.go":  "package core\n",
		"leaf/a.go":  "package leaf\n",
		"tool/a.go":  "package tool\n",
		"other/x.go": "package other // not listed by the stub\n",
	})
	type pkg struct {
		ImportPath, Dir string
		Imports         []string
	}
	var listing []byte
	for _, p := range []pkg{
		{"m", dir, []string{"m/core"}},
		{"m/core", filepath.Join(dir, "core"), nil},
		{"m/leaf", filepath.Join(dir, "leaf"), nil},
		{"m/tool", filepath.Join(dir, "tool"), []string{"m/core"}},
	} {
		data, _ := json.Marshal(p)
		listing = append(append(listing, data...), '\n')
	}
	file := filepath.Join(filepath.Dir(log), "go-list.json")
	if err := os.WriteFile(file, listing, 0o644); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, dir: dir, log: log, env: testhelper.Env(t)}, file
}

func (f *fixture) runGo(goList []string, args ...string) (int, string) {
	var out bytes.Buffer
	code := Run(Options{Args: append([]string{"--base", "HEAD"}, args...), Dir: f.dir, Env: f.env, Stdout: &out, Stderr: &out, Version: "test", GoList: goList})
	return code, out.String()
}

func TestGoPackagesWithAStubbedGoList(t *testing.T) {
	t.Parallel()
	f, listing := goFixture(t)
	stub := testhelper.Cmd("cat", listing)

	f.write("leaf/a.go", "package leaf // changed\n")
	_, out := f.runGo(stub, "--print")
	f.expect(out, "narrowed", "go: m/leaf")
	if len(field(out, "select:")) != 1 {
		t.Errorf("the selector command must be announced\n%s", out)
	}

	f.write("core/a.go", "package core // changed\n")
	code, out := f.runGo(stub)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	f.expect(out, "narrowed", "go: m m/core m/leaf m/tool")
	if want := []string{"go-test m m/core m/leaf m/tool"}; !reflect.DeepEqual(f.logged(), want) {
		t.Errorf("ran %v, want %v", f.logged(), want)
	}

	_, out = f.runGo(testhelper.Cmd("exit", "1"), "--print")
	if field(out, "verdict:")[0] != "full" || !strings.HasPrefix(field(out, "reason:")[0], "rule go: go list failed") {
		t.Errorf("a failing go list must mean the full suite\n%s", out)
	}
	_, out = f.runGo([]string{"code-intel-no-such-go"}, "--print")
	if field(out, "verdict:")[0] != "full" || !strings.HasPrefix(field(out, "reason:")[0], "rule go: go list failed") {
		t.Errorf("a missing go must mean the full suite\n%s", out)
	}

	f.write("other/x.go", "package other // changed\n")
	_, out = f.runGo(stub, "--print")
	f.expect(out, "narrowed", "go: m m/core m/leaf m/tool") // other/ falls to its nearest listed ancestor, the root package
}

func TestPrintRunsNothingAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.write("notes.txt", "changed\n")              // full
	f.write("apps/api/src/server.ts", "changed\n") // and a package
	code, out := f.run("--print")
	if code != 0 || len(field(out, "run:")) != 2 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if len(f.logged()) != 0 {
		t.Errorf("--print ran commands: %v", f.logged())
	}
	for _, name := range []string{"check-changed.log", "code-intel"} {
		if _, err := os.Stat(filepath.Join(f.dir, ".git", name)); !os.IsNotExist(err) {
			t.Errorf("--print wrote .git/%s", name)
		}
	}
}

func TestRunOrderAndFirstFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.write("packages/store/src/index.ts", "changed\n")
	f.write("scripts/foo.sh", "changed\n")
	code, out := f.run()
	if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), "check-changed: passed") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	want := []string{"build", "test apps/api/ packages/store/", "integration", "script scripts/test-foo.sh"}
	if !reflect.DeepEqual(f.logged(), want) {
		t.Errorf("ran %v\nwant %v", f.logged(), want)
	}
	if got := len(field(out, "running:")); got != 4 {
		t.Errorf("each command must be printed before it runs, got %d lines\n%s", got, out)
	}

	failing := newFixture(t, func(p map[string]any) {
		log := p["full"].(map[string]any)["run"].([][]string)[0][3]
		p["rules"].([]any)[0].(map[string]any)["run"] = [][]string{
			testhelper.Cmd("append", log, "one"),
			testhelper.Cmd("append", log, "two", "exit", "3"),
			testhelper.Cmd("append", log, "three"),
		}
	})
	failing.write("apps/solo/src/a.ts", "changed\n")
	for attempt := 1; attempt <= 2; attempt++ { // a failure is never cached
		code, out = failing.run()
		if code != 3 || len(field(out, "FAILED (exit 3):")) != 1 || strings.Contains(out, "check-changed: passed") {
			t.Fatalf("attempt %d: exit %d, want 3\n%s", attempt, code, out)
		}
	}
	want = []string{"build", "one", "two", "build", "one", "two"}
	if !reflect.DeepEqual(failing.logged(), want) {
		t.Errorf("ran %v\nwant %v", failing.logged(), want)
	}

	absent := newFixture(t, func(p map[string]any) {
		p["full"].(map[string]any)["build"] = [][]string{{"code-intel-no-such-command", "x y"}}
	})
	absent.write("notes.txt", "changed\n")
	code, out = absent.run()
	if code != 127 || !strings.Contains(out, "FAILED (exit 127): code-intel-no-such-command 'x y'") || len(absent.logged()) != 0 {
		t.Errorf("a command that cannot start: exit %d, ran %v\n%s", code, absent.logged(), out)
	}
}

func TestPassRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.write("apps/solo/src/a.ts", "changed\n")
	once := []string{"build", "test apps/solo/", "integration"}

	if code, out := f.run(); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	code, out := f.run()
	if code != 0 || len(field(out, "this exact tree already passed (")) != 1 || strings.Contains(out, "running:") {
		t.Fatalf("the second run must be a cache hit: exit %d\n%s", code, out)
	}
	if !reflect.DeepEqual(f.logged(), once) {
		t.Fatalf("the second run executed commands: %v", f.logged())
	}

	f.write("apps/solo/src/a.ts", "changeD\n") // one byte
	if code, out := f.run(); code != 0 || strings.Contains(out, "already passed") {
		t.Fatalf("a one-byte change must invalidate the record: exit %d\n%s", code, out)
	}
	f.write("apps/solo/src/untracked.ts", "new\n") // the key covers untracked files
	if code, out := f.run(); code != 0 || strings.Contains(out, "already passed") {
		t.Fatalf("a new untracked file must invalidate the record: exit %d\n%s", code, out)
	}
	if want := append(append(append([]string{}, once...), once...), once...); !reflect.DeepEqual(f.logged(), want) {
		t.Errorf("ran %v\nwant %v", f.logged(), want)
	}

	// The key also covers the tool version and the profile's bytes, so a pass
	// recorded by another build or under another profile is not reused.
	var buf bytes.Buffer
	other := Options{Args: []string{"--base", "HEAD"}, Dir: f.dir, Env: f.env, Stdout: &buf, Stderr: &buf, Version: "another-build"}
	if code := Run(other); code != 0 || strings.Contains(buf.String(), "already passed") {
		t.Fatalf("another tool version must not reuse the record: exit %d\n%s", code, buf.String())
	}
	outside := filepath.Join(testhelper.TempDir(t), "profile.json")
	data, _ := os.ReadFile(filepath.Join(f.dir, ".code-intel.json"))
	for i, content := range [][]byte{data, append(data, '\n')} {
		if err := os.WriteFile(outside, content, 0o644); err != nil {
			t.Fatal(err)
		}
		code, out := f.run("--profile", outside)
		if cached := strings.Contains(out, "already passed"); code != 0 || cached != (i == 0) {
			t.Fatalf("profile bytes #%d: exit %d, cached %v\n%s", i, code, cached, out)
		}
	}
	once5 := append(append(append(append(append([]string{}, once...), once...), once...), once...), once...)
	if !reflect.DeepEqual(f.logged(), once5) {
		t.Errorf("ran %v\nwant five runs of %v", f.logged(), once)
	}

	passes, err := os.ReadDir(filepath.Join(f.dir, ".git", "code-intel", "passes"))
	if err != nil || len(passes) != 5 {
		t.Fatalf("want 5 pass records, got %d (%v)", len(passes), err)
	}
	stamp, _ := os.ReadFile(filepath.Join(f.dir, ".git", "code-intel", "passes", passes[0].Name()))
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(string(stamp))); err != nil || len(passes[0].Name()) != 64 {
		t.Errorf("a pass record is a SHA-256 name holding an RFC 3339 time, got %s: %q", passes[0].Name(), stamp)
	}

	var verdicts []string
	for _, line := range testhelper.Lines(t, filepath.Join(f.dir, ".git", "check-changed.log")) {
		cols := strings.Split(line, "\t")
		if len(cols) != 5 || cols[1] != "main" || cols[3] != "0" {
			t.Fatalf("bad log line %q", line)
		}
		if _, err := time.Parse(time.RFC3339, cols[0]); err != nil {
			t.Errorf("bad log time %q", cols[0])
		}
		verdicts = append(verdicts, cols[2])
	}
	if want := []string{"narrowed", "cached", "narrowed", "narrowed", "narrowed", "cached", "narrowed"}; !reflect.DeepEqual(verdicts, want) {
		t.Errorf("logged verdicts %v, want %v", verdicts, want)
	}
}

func TestRealIndexIsNeverWritten(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.write("apps/solo/src/a.ts", "staged\n")
	testhelper.Git(t, f.dir, "add", "apps/solo/src/a.ts")
	f.write("apps/api/src/server.ts", "unstaged\n")
	f.write("apps/api/src/untracked.ts", "untracked\n")
	// Same content, newer timestamp: the case in which git refreshes the index.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(f.dir, "scripts", "foo.sh"), later, later); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(f.dir, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--print"}, {}, {}} {
		if code, out := f.run(args...); code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		after, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("the real index changed during `changed %s`", strings.Join(args, " "))
		}
	}
	if status := testhelper.Git(t, f.dir, "status", "--porcelain"); !strings.Contains(status, "?? apps/api/src/untracked.ts") {
		t.Errorf("the untracked file must still be untracked:\n%s", status)
	}
}

func TestHookEnvironmentIsScrubbed(t *testing.T) {
	t.Parallel()
	seen := filepath.Join(testhelper.TempDir(t), "seen")
	f := newFixture(t, func(p map[string]any) {
		p["full"].(map[string]any)["build"] = [][]string{testhelper.Cmd("gitenv", seen)}
		p["full"].(map[string]any)["run"] = [][]string{testhelper.Cmd("gitenv", seen)}
		p["rules"].([]any)[2].(map[string]any)["requires"] = [][]string{testhelper.Cmd("gitenv", seen)}
	})
	f.write("plugin/tool.py", "changed\n") // reaches the probe
	f.write("notes.txt", "changed\n")      // forces the full suite

	// What git exports to a hook in a linked worktree, pointed at another
	// repository: if any of it survived, the tool and its children would act there.
	decoy := testhelper.Repo(t, map[string]string{"decoy.txt": "decoy\n"})
	decoyIndex, _ := os.ReadFile(filepath.Join(decoy, ".git", "index"))
	env := append(f.env,
		"GIT_DIR="+filepath.Join(decoy, ".git"),
		"GIT_WORK_TREE="+decoy,
		"GIT_INDEX_FILE="+filepath.Join(decoy, ".git", "index"),
		"GIT_COMMON_DIR="+filepath.Join(decoy, ".git"),
		"GIT_PREFIX=",
		"GIT_OBJECT_DIRECTORY="+filepath.Join(decoy, ".git", "objects"),
	)
	code, out := f.runIn(f.dir, env, "--base", "HEAD")
	if code != 0 || !strings.Contains(out, "check-changed: passed") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	f.expect(out, "full", "notes.txt is not covered by any rule")

	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("the stand-in commands did not run: %v", err)
	}
	if len(data) != 0 {
		t.Errorf("child commands inherited git's repository binding:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git", "check-changed.log")); err != nil {
		t.Errorf("the run was not recorded in its own repository: %v", err)
	}
	if _, err := os.Stat(filepath.Join(decoy, ".git", "check-changed.log")); !os.IsNotExist(err) {
		t.Error("the run was recorded in the repository GIT_DIR pointed at")
	}
	if after, _ := os.ReadFile(filepath.Join(decoy, ".git", "index")); !bytes.Equal(decoyIndex, after) {
		t.Error("the index GIT_INDEX_FILE pointed at was written")
	}
}

func TestScrubEnvCoversGitsOwnList(t *testing.T) {
	t.Parallel()
	env := []string{"PATH=/bin", "GIT_AUTHOR_NAME=kept", "GIT_CONFIG_GLOBAL=kept"}
	for _, name := range gitx.BindingVars {
		env = append(env, name+"=x")
	}
	if got := gitx.ScrubEnv(env); !reflect.DeepEqual(got, env[:3]) {
		t.Errorf("ScrubEnv left %v", got)
	}
	if len(gitx.BindingVars) != 15 {
		t.Errorf("the scrub list has %d names, want 15", len(gitx.BindingVars))
	}

	// git is the authority on which variables bind a repository: whatever the
	// installed version lists is removed as well, known to this tool or not.
	f := newFixture(t, nil)
	hook := append([]string{}, f.env...)
	listed := strings.Fields(testhelper.Git(t, f.dir, "rev-parse", "--local-env-vars"))
	for _, name := range listed {
		hook = append(hook, name+"=")
	}
	repo, err := gitx.Open(f.dir, hook)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range repo.Env() {
		name, _, _ := strings.Cut(kv, "=")
		for _, bound := range listed {
			if name == bound {
				t.Errorf("%s survived", name)
			}
		}
	}
	if len(listed) < 10 {
		t.Errorf("git listed only %d repository-local variables: %v", len(listed), listed)
	}
}

// makeRacilyClean puts name into git's racily clean state deterministically:
// the index entry records mtime X, the index file itself has mtime X, and the
// file is then rewritten with different bytes of the same size and given
// mtime X again. Only a content check can see the edit; git does one because
// the entry is not older than the index. ctime is excluded (core.trustctime)
// so the test does not depend on the wall clock.
func makeRacilyClean(t *testing.T, dir, name, sameSize string) {
	t.Helper()
	testhelper.Git(t, dir, "config", "core.trustctime", "false")
	file := filepath.Join(dir, filepath.FromSlash(name))
	old, err := os.ReadFile(file)
	if err != nil || len(old) != len(sameSize) || string(old) == sameSize {
		t.Fatalf("bad fixture: %q -> %q (%v)", old, sameSize, err)
	}
	x := time.Unix(time.Now().Add(-time.Hour).Unix(), 0)
	if err := os.Chtimes(file, x, x); err != nil {
		t.Fatal(err)
	}
	testhelper.Git(t, dir, "update-index", "--refresh")
	if err := os.Chtimes(filepath.Join(dir, ".git", "index"), x, x); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(sameSize), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, x, x); err != nil {
		t.Fatal(err)
	}
}

func TestRacilyCleanEditIsSeen(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--print"}, {}} {
		f := newFixture(t, nil)
		makeRacilyClean(t, f.dir, "apps/solo/src/a.ts", "export []\n")
		code, out := f.run(args...)
		if code != 0 {
			t.Fatalf("changed %v: exit %d\n%s", args, code, out)
		}
		f.expect(out, "narrowed", "workspace packages: apps/solo")
	}
}

func TestGitWarningsMeanFull(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not deny reads on Windows the way chmod 000 does on Unix")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory anyway, so git has nothing to warn about")
	}
	for _, args := range [][]string{{"--print"}, {}} {
		f := newFixture(t, nil)
		f.write("apps/solo/locked/hidden.ts", "untracked and unreadable\n")
		locked := filepath.Join(f.dir, "apps", "solo", "locked")
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) }) // so t.TempDir can remove it
		code, out := f.run(args...)
		if code != 0 && len(args) == 1 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		reason := field(out, "reason:")
		if v := field(out, "verdict:"); len(v) != 1 || v[0] != "full" || len(reason) != 1 ||
			!strings.HasPrefix(reason[0], "git could not list the changed files: ") || !strings.Contains(reason[0], "Permission denied") {
			t.Fatalf("changed %v: a warning from git must mean the full suite\n%s", args, out)
		}
	}
}

// withSubmodule adds a submodule at sub/ to the fixture, with a rule that
// takes it, and commits both. It returns the submodule's work tree.
func withSubmodule(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, func(p map[string]any) {
		p["rules"] = append(p["rules"].([]any), map[string]any{
			"name": "sub", "match": []string{"sub", "sub/**"}, "backend": "paths",
			"run": [][]string{testhelper.Cmd("append", p["full"].(map[string]any)["run"].([][]string)[0][3], "sub-test")},
		})
	})
	upstream := testhelper.Repo(t, map[string]string{"s.txt": "s\n"})
	testhelper.Git(t, f.dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", upstream, "sub")
	testhelper.Git(t, f.dir, "commit", "-q", "-m", "add a submodule")
	return f
}

func TestSubmodulePointerChangeIsSeen(t *testing.T) {
	t.Parallel()
	for name, hide := range map[string]func(f *fixture){
		".gitmodules ignore = all": func(f *fixture) {
			testhelper.Git(t, f.dir, "config", "-f", ".gitmodules", "submodule.sub.ignore", "all")
			testhelper.Git(t, f.dir, "commit", "-q", "-am", "ignore the submodule")
		},
		"diff.ignoreSubmodules = all": func(f *fixture) {
			testhelper.Git(t, f.dir, "config", "diff.ignoreSubmodules", "all")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := withSubmodule(t)
			hide(f)
			sub := filepath.Join(f.dir, "sub")
			testhelper.Write(t, sub, map[string]string{"s.txt": "moved\n"})
			testhelper.Git(t, sub, "commit", "-q", "-am", "move the submodule")
			code, out := f.run("--print")
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, out)
			}
			f.expect(out, "narrowed", "sub: sub")
		})
	}
}

func TestSubmoduleStateIsNeverCached(t *testing.T) {
	t.Parallel()
	f := withSubmodule(t)
	sub := filepath.Join(f.dir, "sub")
	for i, state := range []string{"dirty state one\n", "dirty state two\n"} {
		testhelper.Write(t, sub, map[string]string{"s.txt": state})
		code, out := f.run()
		if code != 0 || strings.Contains(out, "already passed") {
			t.Fatalf("run %d: two different states inside a submodule must not share a pass record: exit %d\n%s", i, code, out)
		}
		if notes := field(out, "note:"); len(notes) != 1 || !strings.Contains(notes[0], "submodule") {
			t.Errorf("run %d: the output must say why no pass record is used\n%s", i, out)
		}
	}
	if got := f.logged(); !reflect.DeepEqual(got, []string{"sub-test", "sub-test"}) {
		t.Errorf("ran %v", got)
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git", "code-intel", "passes")); !os.IsNotExist(err) {
		t.Errorf("a pass record was written for a repository with submodules (%v)", err)
	}
}

func TestPassKeyDescribesTheSelectedTree(t *testing.T) {
	t.Parallel()
	// The probe edits a file in another rule's territory while the tool is
	// deciding: the edit lands after the changed files were listed. The pass
	// record must describe what was selected, so the next run, which sees
	// the edit, cannot be a cache hit.
	var target string
	f := newFixture(t, func(p map[string]any) {
		p["rules"].([]any)[2].(map[string]any)["requires"] = [][]string{testhelper.Cmd("put", "TARGET", "export const late = 1")}
	})
	target = filepath.Join(f.dir, "apps", "solo", "src", "a.ts")
	data, _ := os.ReadFile(filepath.Join(f.dir, ".code-intel.json"))
	quoted, _ := json.Marshal(target)
	f.write(".code-intel.json", strings.Replace(string(data), `"TARGET"`, string(quoted), 1))
	testhelper.Git(t, f.dir, "commit", "-q", "-am", "point the probe at the target")

	f.write("plugin/tool.py", "changed\n")
	if code, out := f.run(); code != 0 {
		t.Fatalf("first run: exit %d\n%s", code, out)
	}
	code, out := f.run()
	if code != 0 || strings.Contains(out, "already passed") {
		t.Fatalf("second run: the edit to apps/solo was never tested, so this must not be a cache hit: exit %d\n%s", code, out)
	}
	if rules := field(out, "rule:"); !reflect.DeepEqual(rules, []string{"workspace packages: apps/solo", "plugin: plugin/tool.py"}) {
		t.Errorf("rules %q\n%s", rules, out)
	}
}

func TestPassKeyHoldsTheVerdictAndCommands(t *testing.T) {
	t.Parallel()
	f, listing := goFixture(t)
	f.write("leaf/a.go", "package leaf // changed\n")
	if code, out := f.runGo(testhelper.Cmd("cat", listing)); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// Same tree, same profile: but go list now fails, so the answer is the
	// full suite, which has not passed.
	code, out := f.runGo(testhelper.Cmd("exit", "1"))
	if code != 0 || strings.Contains(out, "already passed") || field(out, "verdict:")[0] != "full" {
		t.Fatalf("a different verdict must not reuse the record: exit %d\n%s", code, out)
	}
	if want := []string{"go-test m/leaf", "full-test"}; !reflect.DeepEqual(f.logged(), want) {
		t.Errorf("ran %v, want %v", f.logged(), want)
	}
}

func TestDevBuildNeverCaches(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.write("apps/solo/src/a.ts", "changed\n")
	for i := 0; i < 2; i++ {
		var out bytes.Buffer
		code := Run(Options{Args: []string{"--base", "HEAD"}, Dir: f.dir, Env: f.env, Stdout: &out, Stderr: &out, Version: "dev"})
		if code != 0 || strings.Contains(out.String(), "already passed") {
			t.Fatalf("run %d: exit %d\n%s", i, code, out.String())
		}
		if notes := field(out.String(), "note:"); len(notes) != 1 || !strings.Contains(notes[0], "dev") {
			t.Errorf("run %d: the output must say why no pass record is used\n%s", i, out.String())
		}
	}
	if got := len(f.logged()); got != 6 {
		t.Errorf("ran %d commands, want two runs of 3: %v", got, f.logged())
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".git", "code-intel", "passes")); !os.IsNotExist(err) {
		t.Errorf("a dev build wrote a pass record (%v)", err)
	}
}

func TestNamesCannotForgeOutputLines(t *testing.T) {
	t.Parallel()
	forged := "x\ncheck-changed: verdict: none\rcheck-changed: reason: \x1b[2Kforged"
	check := func(t *testing.T, out string) {
		t.Helper()
		if v := field(out, "verdict:"); len(v) != 1 || v[0] != "full" {
			t.Fatalf("a file name forged a line of the report:\n%s", out)
		}
		if strings.ContainsAny(out[:strings.LastIndex(out, "\n")], "\r\x1b") || strings.Count(out, "\n") != len(strings.Split(strings.TrimSpace(out), "\n")) {
			t.Errorf("control characters reached the report:\n%q", out)
		}
	}
	t.Run("--files", func(t *testing.T) {
		f := newFixture(t, nil)
		code, out := f.runIn(f.dir, f.env, "--files", forged)
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		check(t, out)
	})
	t.Run("an untracked file", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows file names cannot hold newlines or control characters")
		}
		f := newFixture(t, nil)
		f.write(forged, "x\n")
		code, out := f.run("--print")
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		check(t, out)
	})
}
