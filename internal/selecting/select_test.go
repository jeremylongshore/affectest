package selecting

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeremylongshore/code-intel/internal/profile"
	"github.com/jeremylongshore/code-intel/internal/testhelper"
)

type fakeExec struct {
	probeErr error
	out      []byte
	outErr   error
	env      []string
}

func (f *fakeExec) Probe([]string) error { return f.probeErr }
func (f *fakeExec) Output(_ []string, extraEnv ...string) ([]byte, error) {
	f.env = extraEnv
	return f.out, f.outErr
}

func parse(t *testing.T, text string) *profile.Profile {
	t.Helper()
	p, problems := profile.Parse([]byte(text))
	if len(problems) != 0 {
		t.Fatalf("test profile is invalid: %v", problems)
	}
	return p
}

const base = `{"version":1,"ignore":["*.md","docs/**"],"full_triggers":["go.mod",".github/**"],
"full":{"build":[["make"]],"run":[["all"]]},"rules":[`

func TestOrderOfChecks(t *testing.T) {
	p := parse(t, base+`{"name":"src","match":["src/**"],"backend":"paths","build":[["make"]],"run":[["t"]]},
		{"name":"all md","match":["**/*.md"],"backend":"paths","run":[["never"]]}]}`)
	root := t.TempDir()
	cases := []struct {
		name    string
		files   []string
		verdict string
		reason  string
	}{
		{"nothing changed", nil, None, "0 changed path(s)"},
		{"ignored only", []string{"README.md", "docs/a/b.txt"}, None, "2 changed path(s), none can change a test result"},
		{"ignore wins over a later rule", []string{"NOTES.md"}, None, ""},
		{"trigger", []string{"go.mod"}, Full, "go.mod can affect any test"},
		{"trigger beside a covered file", []string{"src/a.go", ".github/workflows/ci.yml"}, Full, ".github/workflows/ci.yml can affect any test"},
		{"uncovered", []string{"src/a.go", "other/x"}, Full, "other/x is not covered by any rule"},
		{"first reason is kept", []string{"a/uncovered", "go.mod"}, Full, "a/uncovered is not covered by any rule"},
		{"covered", []string{"src/a.go"}, Narrowed, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Select(p, c.files, "", Options{Root: root})
			if s.Verdict != c.verdict || !strings.Contains(s.Reason, c.reason) {
				t.Errorf("got %s %q, want %s %q", s.Verdict, s.Reason, c.verdict, c.reason)
			}
			if c.verdict == Full && !reflect.DeepEqual(s.Commands(), [][]string{{"make"}, {"all"}}) {
				t.Errorf("full commands = %v", s.Commands())
			}
			if c.verdict == None && len(s.Commands()) != 0 {
				t.Errorf("none must run nothing, got %v", s.Commands())
			}
		})
	}
	if s := Select(p, []string{"README.md"}, "cannot find a merge base with origin/main", Options{Root: root}); s.Verdict != Full || s.Reason != "cannot find a merge base with origin/main" {
		t.Errorf("an earlier reason must force the full suite, got %+v", s)
	}
}

func TestRulesCombine(t *testing.T) {
	p := parse(t, base+`
		{"name":"a","match":["a/**"],"backend":"paths","build":[["make"]],"run":[["test-a","{files}"],["shared"]]},
		{"name":"b","match":["b/**"],"backend":"paths","build":[["make"],["gen"]],"run":[["shared"],["test-b"]],"also":[["after-b"]]}]}`)
	root := t.TempDir()
	testhelper.Write(t, root, map[string]string{"a/1": "", "a/2": "", "b/1": ""})
	s := Select(p, []string{"b/1", "a/2", "a/1", "a/1"}, "", Options{Root: root})
	if s.Verdict != Narrowed {
		t.Fatalf("got %+v", s)
	}
	want := [][]string{{"make"}, {"gen"}, {"test-a", "a/1", "a/2"}, {"shared"}, {"test-b"}, {"after-b"}}
	if !reflect.DeepEqual(s.Commands(), want) {
		t.Errorf("commands = %v\nwant       %v", s.Commands(), want)
	}
	if !reflect.DeepEqual(s.Rules, []RuleResult{{"a", "a/1 a/2"}, {"b", "b/1"}}) {
		t.Errorf("rules = %v", s.Rules)
	}
	if s.Detail() != "a: a/1 a/2; b: b/1" {
		t.Errorf("detail = %q", s.Detail())
	}
}

func TestPathsBackend(t *testing.T) {
	root := t.TempDir()
	testhelper.Write(t, root, map[string]string{"src/a.ts": ""})
	related := parse(t, base+`{"name":"related","match":["src/**"],"backend":"paths","run":[["vitest","related","{files}"]]}]}`)
	if s := Select(related, []string{"src/a.ts", "src/gone.ts"}, "", Options{Root: root}); s.Verdict != Full || !strings.Contains(s.Reason, "src/gone.ts does not exist") {
		t.Errorf("a deleted file under a {files} rule must be a full run, got %+v", s)
	}
	fixed := parse(t, base+`{"name":"fixed","match":["src/**"],"backend":"paths","run":[["run-all"]]}]}`)
	if s := Select(fixed, []string{"src/gone.ts"}, "", Options{Root: root}); s.Verdict != Narrowed {
		t.Errorf("a rule without {files} does not need the file to exist, got %+v", s)
	}

	probed := parse(t, base+`{"name":"probed","match":["src/**"],"backend":"paths","requires":[["python3","-c","import testmon"]],"run":[["pytest"]]}]}`)
	if s := Select(probed, []string{"src/a.ts"}, "", Options{Root: root, Exec: &fakeExec{}}); s.Verdict != Narrowed {
		t.Errorf("passing probe: got %+v", s)
	}
	s := Select(probed, []string{"src/a.ts"}, "", Options{Root: root, Exec: &fakeExec{probeErr: errors.New("exit 1")}})
	if s.Verdict != Full || s.Reason != "rule probed: python3 -c import testmon failed" {
		t.Errorf("failing probe: got %+v", s)
	}
	if s := Select(probed, []string{"README.md"}, "", Options{Root: root, Exec: &fakeExec{probeErr: errors.New("exit 1")}}); s.Verdict != None {
		t.Errorf("a rule no file reached must not be probed, got %+v", s)
	}
}

func TestBesideBackend(t *testing.T) {
	root := t.TempDir()
	testhelper.Write(t, root, map[string]string{
		"scripts/foo.sh": "", "scripts/test-foo.sh": "", "scripts/lonely.sh": "",
		"scripts/eval/run.sh": "", "scripts/eval/test-run.sh": "", "scripts/eval/run.test.sh": "",
		"build.sh": "", "test-build.sh": "",
	})
	p := parse(t, base+`{"name":"beside","match":["scripts/**","*.sh"],"backend":"beside",
		"candidates":["{dir}/test-{base}","{dir}/{stem}.test{ext}"],"run":[["bash","{test}"]]}]}`)
	cases := []struct {
		name  string
		files []string
		tests string
		full  string
	}{
		{"source with a test", []string{"scripts/foo.sh"}, "scripts/test-foo.sh", ""},
		{"the test itself", []string{"scripts/test-foo.sh"}, "scripts/test-foo.sh", ""},
		{"source and its test", []string{"scripts/foo.sh", "scripts/test-foo.sh"}, "scripts/test-foo.sh", ""},
		{"every existing candidate", []string{"scripts/eval/run.sh"}, "scripts/eval/run.test.sh scripts/eval/test-run.sh", ""},
		{"root-level file", []string{"build.sh"}, "test-build.sh", ""},
		{"no test", []string{"scripts/foo.sh", "scripts/lonely.sh"}, "", "scripts/lonely.sh has no test beside it"},
		{"deleted test", []string{"scripts/test-gone.sh"}, "", "scripts/test-gone.sh has no test beside it"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Select(p, c.files, "", Options{Root: root})
			if c.full != "" {
				if s.Verdict != Full || s.Reason != c.full {
					t.Errorf("got %+v, want full: %s", s, c.full)
				}
				return
			}
			if s.Verdict != Narrowed || s.Rules[0].Selected != c.tests {
				t.Fatalf("got %+v, want tests %q", s, c.tests)
			}
			var want [][]string
			for _, test := range strings.Fields(c.tests) {
				want = append(want, []string{"bash", test})
			}
			if !reflect.DeepEqual(s.Run, want) {
				t.Errorf("run = %v, want %v", s.Run, want)
			}
		})
	}

	together := parse(t, base+`{"name":"beside","match":["scripts/**"],"backend":"beside",
		"candidates":["{dir}/test-{base}","{dir}/{stem}.test{ext}"],"run":[["runner","{tests}"]]}]}`)
	s := Select(together, []string{"scripts/eval/run.sh", "scripts/foo.sh"}, "", Options{Root: root})
	want := [][]string{{"runner", "scripts/eval/run.test.sh", "scripts/eval/test-run.sh", "scripts/test-foo.sh"}}
	if !reflect.DeepEqual(s.Run, want) {
		t.Errorf("{tests} run = %v, want %v", s.Run, want)
	}
}

func TestCandidate(t *testing.T) {
	cases := []struct{ tmpl, file, want string }{
		{"{dir}/test-{base}", "scripts/foo.sh", "scripts/test-foo.sh"},
		{"{dir}/test-{base}", "foo.sh", "test-foo.sh"},
		{"{dir}/{stem}.test{ext}", "src/a/b.spec.ts", "src/a/b.spec.test.ts"},
		{"{dir}/{stem}_test{ext}", "pkg/x.go", "pkg/x_test.go"},
		{"tests/{dir}/test_{base}", "app/models/user.py", "tests/app/models/test_user.py"},
		{"{dir}/{stem}.test{ext}", "bin/tool", "bin/tool.test"},
		{"{dir}/{stem}.test{ext}", ".env", ".env.test"},
	}
	for _, c := range cases {
		if got := candidate(c.tmpl, c.file); got != c.want {
			t.Errorf("candidate(%q, %q) = %q, want %q", c.tmpl, c.file, got, c.want)
		}
	}
}

func workspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	testhelper.Write(t, root, map[string]string{
		"packages/schema/package.json":           `{"name":"@x/schema"}`,
		"packages/store/package.json":            `{"name":"@x/store","dependencies":{"@x/schema":"workspace:*","left-pad":"1"}}`,
		"packages/tools/package.json":            `{"name":"@x/tools","peerDependencies":{"@x/schema":"*"}}`,
		"apps/api/package.json":                  `{"name":"@x/api","devDependencies":{"@x/store":"workspace:*"}}`,
		"apps/web/package.json":                  `{"name":"@x/web","optionalDependencies":{"@x/tools":"*"}}`,
		"apps/solo/package.json":                 `{"name":"@x/solo"}`,
		"packages/notes/readme.txt":              "a directory without a manifest",
		"apps/api/node_modules/dep/package.json": `{"name":"dep"}`,
	})
	return root
}

const wsProfile = base + `{"name":"ws","match":["apps/**","packages/**"],"backend":"js-workspace",
	"package_roots":["apps/*","packages/*"],"build":[["build"]],
	"run":[["vitest","{dirs}"],["byname","{names}"],["pnpm","{filters}","test"]],"also":[["integration"]]}]}`

func TestWorkspaceBackend(t *testing.T) {
	root := workspace(t)
	p := parse(t, wsProfile)
	cases := []struct {
		name  string
		files []string
		dirs  string
		full  string
	}{
		{"leaf selects only itself", []string{"apps/solo/src/a.ts"}, "apps/solo", ""},
		{"a dependent is not a dependency", []string{"apps/api/src/a.ts"}, "apps/api", ""},
		{"shared selects every dependent, transitively, through all four dependency kinds",
			[]string{"packages/schema/src/index.ts"}, "apps/api apps/web packages/schema packages/store packages/tools", ""},
		{"middle of the graph", []string{"packages/store/a.ts"}, "apps/api packages/store", ""},
		{"markdown inside a package still counts", []string{"apps/solo/README.md"}, "apps/solo", ""},
		{"two packages", []string{"apps/solo/a", "apps/api/b"}, "apps/api apps/solo", ""},
		{"package directory without a manifest", []string{"packages/notes/readme.txt"}, "", "packages/notes has no package.json (a package was added or removed)"},
		{"removed package", []string{"packages/gone/src/a.ts"}, "", "packages/gone has no package.json (a package was added or removed)"},
		{"file directly under a root", []string{"packages/loose.ts"}, "", "packages/loose.ts is not inside any workspace package"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Select(p, c.files, "", Options{Root: root})
			if c.full != "" {
				if s.Verdict != Full || s.Reason != c.full {
					t.Errorf("got %+v, want full: %s", s, c.full)
				}
				return
			}
			if s.Verdict != Narrowed || s.Rules[0].Selected != c.dirs {
				t.Fatalf("got %+v, want %q", s, c.dirs)
			}
		})
	}

	s := Select(p, []string{"packages/store/a.ts"}, "", Options{Root: root})
	want := [][]string{{"build"}, {"vitest", "apps/api/", "packages/store/"}, {"byname", "@x/api", "@x/store"},
		{"pnpm", "--filter", "@x/api", "--filter", "@x/store", "test"}, {"integration"}}
	if !reflect.DeepEqual(s.Commands(), want) {
		t.Errorf("commands = %v\nwant       %v", s.Commands(), want)
	}
}

func TestWorkspaceBadManifests(t *testing.T) {
	p := parse(t, wsProfile)
	cases := []struct{ name, file, content, reason string }{
		{"invalid JSON anywhere in the workspace", "apps/web/package.json", `{"name":`, "apps/web/package.json is not valid JSON"},
		{"no name", "apps/web/package.json", `{}`, "apps/web/package.json has no name"},
		{"duplicate name", "apps/web/package.json", `{"name":"@x/api"}`, "apps/api and apps/web are both named @x/api"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := workspace(t)
			testhelper.Write(t, root, map[string]string{c.file: c.content})
			s := Select(p, []string{"apps/solo/a.ts"}, "", Options{Root: root})
			if s.Verdict != Full || s.Reason != c.reason {
				t.Errorf("got %+v, want full: %s", s, c.reason)
			}
		})
	}
}

func TestPackageDirs(t *testing.T) {
	root := workspace(t)
	got := PackageDirs(root, []string{"apps/*", "packages/s*", "nowhere/*"})
	want := []string{"apps/api", "apps/solo", "apps/web", "packages/schema", "packages/store"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PackageDirs = %v, want %v", got, want)
	}
	deep := PackageDirs(root, []string{"apps/**"})
	if !reflect.DeepEqual(deep, []string{"apps", "apps/api", "apps/solo", "apps/web"}) {
		t.Errorf("** must walk every directory but node_modules, got %v", deep)
	}
}

func goList(t *testing.T, root string) []byte {
	t.Helper()
	var out []byte
	for _, p := range []goPackage{
		{ImportPath: "m", Dir: root, Imports: []string{"fmt", "m/internal/core"}},
		{ImportPath: "m/internal/core", Dir: filepath.Join(root, "internal", "core"), Imports: []string{"strings"}},
		{ImportPath: "m/internal/api", Dir: filepath.Join(root, "internal", "api"), TestImports: []string{"m/internal/core"}},
		{ImportPath: "m/internal/web", Dir: filepath.Join(root, "internal", "web"), XTestImports: []string{"m/internal/api"}},
		{ImportPath: "m/internal/leaf", Dir: filepath.Join(root, "internal", "leaf")},
		{ImportPath: "elsewhere/x", Dir: filepath.Join(filepath.Dir(root), "elsewhere")},
	} {
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, data...), '\n')
	}
	return out
}

func TestGoBackend(t *testing.T) {
	root := testhelper.TempDir(t)
	p := parse(t, base+`{"name":"go","match":["**"],"backend":"go-packages","run":[["go","test","{packages}"]]}]}`)
	exec := &fakeExec{out: goList(t, root)}
	cases := []struct {
		name     string
		files    []string
		packages string
	}{
		{"leaf", []string{"internal/leaf/a.go"}, "m/internal/leaf"},
		{"imported package selects its importers, tests included, transitively", []string{"internal/core/a.go"}, "m m/internal/api m/internal/core m/internal/web"},
		{"nearest ancestor owns a nested file", []string{"internal/api/testdata/golden/x.json"}, "m/internal/api m/internal/web"},
		{"root package", []string{"main.go"}, "m"},
		{"a directory with no package falls to its nearest ancestor", []string{"internal/doc.txt"}, "m"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Select(p, c.files, "", Options{Root: root, Exec: exec})
			if s.Verdict != Narrowed || s.Rules[0].Selected != c.packages {
				t.Fatalf("got %+v, want %q", s, c.packages)
			}
			want := [][]string{append([]string{"go", "test"}, strings.Fields(c.packages)...)}
			if !reflect.DeepEqual(s.Run, want) {
				t.Errorf("run = %v, want %v", s.Run, want)
			}
		})
	}
	if !reflect.DeepEqual(exec.env, []string{"GOPROXY=off"}) {
		t.Errorf("go list must be run with the module proxy off, got %v", exec.env)
	}

	noRoot := &fakeExec{out: goList(t, root)[len(goList(t, root))-1:]} // nothing
	for name, c := range map[string]struct {
		exec   *fakeExec
		reason string
	}{
		"go list fails":            {&fakeExec{outErr: errors.New("no required module provides package x")}, "rule go: go list failed: no required module provides package x"},
		"unreadable output":        {&fakeExec{out: []byte(`{"ImportPath":`)}, "rule go: go list output could not be read"},
		"no packages":              {noRoot, "rule go: go list reported no packages"},
		"file outside any package": {&fakeExec{out: []byte(`{"ImportPath":"m/a","Dir":` + string(mustJSON(t, filepath.Join(root, "a"))) + `}`)}, "b/x.go is not inside any Go package"},
	} {
		t.Run(name, func(t *testing.T) {
			s := Select(p, []string{"b/x.go"}, "", Options{Root: root, Exec: c.exec})
			if s.Verdict != Full || s.Reason != c.reason {
				t.Errorf("got %+v, want full: %s", s, c.reason)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestGoNestedModuleMeansFull(t *testing.T) {
	root := testhelper.TempDir(t)
	testhelper.Write(t, root, map[string]string{
		"go.mod":                   "module m\n",
		"tools/go.mod":             "module m/tools\n",
		"tools/gen/main.go":        "package main\n",
		"internal/core/a.go":       "package core\n",
		"internal/core/sub/go.mod": "module m/internal/core/sub\n",
		"internal/core/sub/b.go":   "package sub\n",
	})
	p := parse(t, base+`{"name":"go","match":["**"],"backend":"go-packages","run":[["go","test","{packages}"]]}]}`)
	exec := &fakeExec{out: goList(t, root)} // lists the root module's packages only
	for _, c := range []struct {
		file, reason string
	}{
		{"tools/gen/main.go", "tools/gen/main.go is inside tools, which has its own go.mod; go list at the repository root does not cover it"},
		{"internal/core/sub/b.go", "internal/core/sub/b.go is inside internal/core/sub, which has its own go.mod; go list at the repository root does not cover it"},
		{"tools/go.sum", "tools/go.sum is inside tools, which has its own go.mod; go list at the repository root does not cover it"},
		{"gone/go.mod", "gone/go.mod is a Go module file; the packages it affects cannot be read from go list"},
	} {
		s := Select(p, []string{c.file}, "", Options{Root: root, Exec: exec})
		if s.Verdict != Full || s.Reason != c.reason {
			t.Errorf("%s: got %s %q, want full: %s", c.file, s.Verdict, s.Reason, c.reason)
		}
	}
	// The root module's own files still narrow.
	if s := Select(p, []string{"internal/core/a.go"}, "", Options{Root: root, Exec: exec}); s.Verdict != Narrowed {
		t.Errorf("a root-module file: got %+v", s)
	}
}

func TestNamesThatLookLikeOptions(t *testing.T) {
	root := testhelper.TempDir(t)
	testhelper.Write(t, root, map[string]string{
		"-u.ts": "", "--config=evil.ts": "", "src/-fine.ts": "",
		"-x.sh": "", "-x.test.sh": "",
		"-pkg/package.json": `{"name":"dash-dir"}`, "ok/package.json": `{"name":"-evil"}`, "plain/package.json": `{"name":"plain"}`,
	})

	paths := parse(t, base+`{"name":"related","match":["**"],"backend":"paths","run":[["vitest","related","{files}"]]}]}`)
	s := Select(paths, []string{"--config=evil.ts", "-u.ts", "src/-fine.ts"}, "", Options{Root: root})
	if want := [][]string{{"vitest", "related", "./--config=evil.ts", "./-u.ts", "src/-fine.ts"}}; s.Verdict != Narrowed || !reflect.DeepEqual(s.Run, want) {
		t.Errorf("{files}: got %v %v, want %v", s.Verdict, s.Run, want)
	}

	beside := parse(t, base+`{"name":"beside","match":["**"],"backend":"beside","candidates":["{dir}/{stem}.test{ext}"],"run":[["bash","{test}"],["runner","{tests}"]]}]}`)
	s = Select(beside, []string{"-x.sh"}, "", Options{Root: root})
	if want := [][]string{{"bash", "./-x.test.sh"}, {"runner", "./-x.test.sh"}}; s.Verdict != Narrowed || !reflect.DeepEqual(s.Run, want) {
		t.Errorf("{test}/{tests}: got %v %v, want %v", s.Verdict, s.Run, want)
	}

	ws := `{"name":"ws","match":["**"],"backend":"js-workspace","package_roots":["*"],`
	dirs := parse(t, base+ws+`"run":[["vitest","{dirs}"]]}]}`)
	s = Select(dirs, []string{"-pkg/a.ts", "plain/b.ts"}, "", Options{Root: root})
	if want := [][]string{{"vitest", "./-pkg/", "plain/"}}; s.Verdict != Narrowed || !reflect.DeepEqual(s.Run, want) {
		t.Errorf("{dirs}: got %v %v, want %v", s.Verdict, s.Run, want)
	}
	for _, placeholder := range []string{"{names}", "{filters}"} {
		named := parse(t, base+ws+`"run":[["pnpm","`+placeholder+`","test"]]}]}`)
		s = Select(named, []string{"ok/a.ts"}, "", Options{Root: root})
		if s.Verdict != Full || s.Reason != `rule ws: package name "-evil" starts with "-", so it would be read as an option` {
			t.Errorf("%s: got %s %q", placeholder, s.Verdict, s.Reason)
		}
	}
	// A rule that does not pass names along is not affected by them.
	if s = Select(dirs, []string{"ok/a.ts"}, "", Options{Root: root}); s.Verdict != Narrowed {
		t.Errorf("{dirs} with an odd name elsewhere: got %+v", s)
	}

	goRule := parse(t, base+`{"name":"go","match":["**"],"backend":"go-packages","run":[["go","test","{packages}"]]}]}`)
	listing := `{"ImportPath":"-m","Dir":` + string(mustJSON(t, root)) + `}`
	s = Select(goRule, []string{"a.go"}, "", Options{Root: root, Exec: &fakeExec{out: []byte(listing)}})
	if s.Verdict != Full || s.Reason != `rule go: package "-m" starts with "-", so it would be read as an option` {
		t.Errorf("{packages}: got %s %q", s.Verdict, s.Reason)
	}
}

func TestPackageDirsDoesNotFollowSymlinks(t *testing.T) {
	root := workspace(t)
	testhelper.Write(t, root, map[string]string{"elsewhere/pkg/package.json": `{"name":"@x/elsewhere"}`})
	for link, target := range map[string]string{
		"apps/api/loop-a": ".",                // two loops: the walk would branch at every level
		"apps/api/loop-b": "..",               //
		"apps/linked":     "../elsewhere/pkg", // a package reached only through a link
	} {
		if err := os.Symlink(target, filepath.Join(root, filepath.FromSlash(link))); err != nil {
			t.Skipf("cannot create symlinks here: %v", err)
		}
	}
	done := make(chan []string, 1)
	go func() { done <- PackageDirs(root, []string{"apps/**"}) }()
	select {
	case got := <-done:
		if want := []string{"apps", "apps/api", "apps/solo", "apps/web"}; !reflect.DeepEqual(got, want) {
			t.Errorf("PackageDirs = %v, want %v (symlinked directories are not followed)", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("PackageDirs did not return within 10s: it is following a symlink loop")
	}
}

func TestPackageDirsDepthCap(t *testing.T) {
	root := t.TempDir()
	deep := strings.Repeat("d/", maxPackageDepth+5) + "package.json"
	testhelper.Write(t, root, map[string]string{deep: `{"name":"deep"}`})
	got := PackageDirs(root, []string{"**"})
	if len(got) != maxPackageDepth {
		t.Errorf("listed %d directories, want the cap of %d", len(got), maxPackageDepth)
	}
}
