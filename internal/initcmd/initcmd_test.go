package initcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jeremylongshore/code-intel/internal/profile"
	"github.com/jeremylongshore/code-intel/internal/testhelper"
	"github.com/jeremylongshore/code-intel/internal/wiring"
)

func TestMain(m *testing.M) { testhelper.Main(m) }

func run(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := Run(Options{Args: args, Dir: dir, Env: testhelper.Env(t), Stdout: &out, Stderr: &out})
	return code, out.String()
}

// snapshot reads every file under dir except the git directory.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		files[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func loadProfile(t *testing.T, dir string) *profile.Profile {
	t.Helper()
	p, _, problems, err := profile.Load(filepath.Join(dir, profile.DefaultName))
	if err != nil || len(problems) != 0 {
		t.Fatalf("the written profile is not valid: %v %v", err, problems)
	}
	return p
}

func TestStacks(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		backends []string
		runs     [][]string // the first run command of each rule
		full     profile.Full
		triggers []string
	}{
		{
			name: "pnpm workspace with vitest",
			files: map[string]string{
				"package.json":        `{"name":"root","scripts":{"build":"tsc -b","test":"vitest run"},"devDependencies":{"vitest":"^3"}}`,
				"pnpm-workspace.yaml": "packages:\n  - 'apps/*'\n  - \"packages/*\" # libraries\n  - '!**/fixtures/**'\n\ncatalog:\n  - not-a-package\n",
				"pnpm-lock.yaml":      "",
			},
			backends: []string{profile.JSWorkspace},
			runs:     [][]string{{"pnpm", "exec", "vitest", "run", "--passWithNoTests", "{dirs}"}},
			full:     profile.Full{Build: [][]string{{"pnpm", "-s", "build"}}, Run: [][]string{{"pnpm", "-s", "test"}}},
			triggers: []string{"pnpm-lock.yaml", "package.json", "pnpm-workspace.yaml", ".github/**", "tsconfig*.json", "vitest.config.*", profile.DefaultName, ".husky/**"},
		},
		{
			name: "pnpm workspace without a root runner",
			files: map[string]string{
				"package.json":        `{"scripts":{"test":"pnpm -r test"}}`,
				"pnpm-workspace.yaml": "packages: ['libs/*', 'tools/cli']\n",
				"pnpm-lock.yaml":      "",
			},
			backends: []string{profile.JSWorkspace},
			runs:     [][]string{{"pnpm", "{filters}", "test"}},
			full:     profile.Full{Run: [][]string{{"pnpm", "-s", "test"}}},
		},
		{
			name: "npm workspaces field with jest",
			files: map[string]string{
				"package.json": `{"workspaces":{"packages":["packages/*"]},"scripts":{"test":"jest"},"devDependencies":{"jest":"^29"}}`,
			},
			backends: []string{profile.JSWorkspace},
			runs:     [][]string{{"npx", "--no-install", "jest", "--passWithNoTests", "{dirs}"}},
			full:     profile.Full{Run: [][]string{{"npm", "run", "test"}}},
		},
		{
			name:     "single package with vitest and npm",
			files:    map[string]string{"package.json": `{"scripts":{"test":"vitest run"},"devDependencies":{"vitest":"^3"}}`},
			backends: []string{profile.Paths},
			runs:     [][]string{{"npx", "--no-install", "vitest", "related", "--run", "{files}"}},
			full:     profile.Full{Run: [][]string{{"npm", "run", "test"}}},
			triggers: []string{"package-lock.json", "package.json"},
		},
		{
			name:     "single package with jest and yarn",
			files:    map[string]string{"package.json": `{"scripts":{"test":"jest","build":"tsc"},"dependencies":{"jest":"^29"}}`, "yarn.lock": ""},
			backends: []string{profile.Paths},
			runs:     [][]string{{"yarn", "jest", "--findRelatedTests", "{files}"}},
			full:     profile.Full{Build: [][]string{{"yarn", "build"}}, Run: [][]string{{"yarn", "test"}}},
			triggers: []string{"yarn.lock", "jest.config.*"},
		},
		{
			name:     "single package with vitest and bun, no test script",
			files:    map[string]string{"package.json": `{"devDependencies":{"vitest":"^3"}}`, "bun.lock": ""},
			backends: []string{profile.Paths},
			runs:     [][]string{{"bunx", "--no-install", "vitest", "related", "--run", "{files}"}},
			full:     profile.Full{Run: [][]string{{"bunx", "--no-install", "vitest", "run"}}},
		},
		{
			name:     "go module",
			files:    map[string]string{"go.mod": "module m\n"},
			backends: []string{profile.GoPackages},
			runs:     [][]string{{"go", "test", "{packages}"}},
			full:     profile.Full{Run: [][]string{{"go", "test", "./..."}}},
			triggers: []string{"go.mod", "go.sum", ".github/**", profile.DefaultName},
		},
		{
			name:     "python with pyproject",
			files:    map[string]string{"pyproject.toml": "[project]\nname='x'\n"},
			backends: []string{profile.Paths},
			runs:     [][]string{{"pytest", "--testmon"}},
			full:     profile.Full{Run: [][]string{{"pytest"}}},
			triggers: []string{"pyproject.toml", "**/conftest.py"},
		},
		{
			name:     "python with pytest.ini",
			files:    map[string]string{"pytest.ini": "[pytest]\n"},
			backends: []string{profile.Paths},
			runs:     [][]string{{"pytest", "--testmon"}},
			full:     profile.Full{Run: [][]string{{"pytest"}}},
		},
		{
			name: "go and javascript together",
			files: map[string]string{"go.mod": "module m\n",
				"package.json": `{"scripts":{"test":"vitest run"},"devDependencies":{"vitest":"^3"}}`},
			backends: []string{profile.Paths, profile.GoPackages},
			runs:     [][]string{{"npx", "--no-install", "vitest", "related", "--run", "{files}"}, {"go", "test", "{packages}"}},
			full:     profile.Full{Run: [][]string{{"npm", "run", "test"}, {"go", "test", "./..."}}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := testhelper.TempDir(t)
			testhelper.Write(t, dir, c.files)
			before := snapshot(t, dir)

			code, out := run(t, dir, "--dry-run")
			if code != 0 || !strings.Contains(out, "would write "+profile.DefaultName) {
				t.Fatalf("dry run: exit %d\n%s", code, out)
			}
			if !reflect.DeepEqual(snapshot(t, dir), before) {
				t.Fatalf("--dry-run wrote files\n%s", out)
			}

			code, out = run(t, dir)
			if code != 0 || !strings.Contains(out, "wrote "+profile.DefaultName) {
				t.Fatalf("exit %d\n%s", code, out)
			}
			p := loadProfile(t, dir)
			var backends []string
			var runs [][]string
			for _, r := range p.Rules {
				backends = append(backends, r.Backend)
				runs = append(runs, r.Run[0])
			}
			if !reflect.DeepEqual(backends, c.backends) || !reflect.DeepEqual(runs, c.runs) {
				t.Errorf("rules: %v %v\nwant   %v %v", backends, runs, c.backends, c.runs)
			}
			if !reflect.DeepEqual(p.Full, c.full) {
				t.Errorf("full = %+v, want %+v", p.Full, c.full)
			}
			for _, trigger := range c.triggers {
				if !contains(p.FullTriggers, trigger) {
					t.Errorf("full_triggers is missing %s: %v", trigger, p.FullTriggers)
				}
			}
			if !reflect.DeepEqual(p.Ignore, []string{"*.md", "docs/**", "000-docs/**", ".beads/**", "LICENSE"}) || p.Base != "origin/main" {
				t.Errorf("defaults: base %q, ignore %v", p.Base, p.Ignore)
			}

			// A second run changes nothing and does not overwrite the profile.
			edited := strings.Replace(before0(t, dir), `"version": 1`, `"version": 1  `, 1)
			testhelper.Write(t, dir, map[string]string{profile.DefaultName: edited})
			after := snapshot(t, dir)
			code, out = run(t, dir)
			if code != 0 || !strings.Contains(out, "kept "+profile.DefaultName) || strings.Contains(out, "wrote") {
				t.Errorf("second run: exit %d\n%s", code, out)
			}
			if !reflect.DeepEqual(snapshot(t, dir), after) {
				t.Errorf("the second run changed files\n%s", out)
			}

			code, out = run(t, dir, "--force")
			if code != 0 || !strings.Contains(out, "wrote "+profile.DefaultName) || before0(t, dir) == edited {
				t.Errorf("--force must overwrite the profile: exit %d\n%s", code, out)
			}
		})
	}
}

func before0(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, profile.DefaultName))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestWorkspaceRule(t *testing.T) {
	dir := testhelper.TempDir(t)
	testhelper.Write(t, dir, map[string]string{
		"package.json":        `{"scripts":{"test":"vitest run"},"devDependencies":{"vitest":"^3"}}`,
		"pnpm-workspace.yaml": "packages:\n  - 'apps/*'\n  - packages/*\n  - ./tools/cli/\n  - '!**/fixtures/**'\n",
		"pnpm-lock.yaml":      "",
	})
	code, out := run(t, dir)
	if code != 0 || !strings.Contains(out, `note: workspace pattern "!**/fixtures/**" was left out`) {
		t.Fatalf("exit %d\n%s", code, out)
	}
	rule := loadProfile(t, dir).Rules[0]
	if !reflect.DeepEqual(rule.PackageRoots, []string{"apps/*", "packages/*", "tools/cli"}) ||
		!reflect.DeepEqual(rule.Match, []string{"apps/**", "packages/**", "tools/cli/**"}) {
		t.Errorf("roots %v, match %v", rule.PackageRoots, rule.Match)
	}
}

func TestNothingDetected(t *testing.T) {
	dir := testhelper.TempDir(t)
	testhelper.Write(t, dir, map[string]string{"main.rs": "fn main() {}\n"})
	code, out := run(t, dir)
	if code != 1 || !strings.Contains(out, "no full-suite command could be worked out") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, profile.DefaultName)); !os.IsNotExist(err) {
		t.Error("a profile was written for an unknown stack")
	}
	if code, _ := run(t, dir, "--bogus"); code != 2 {
		t.Errorf("unknown argument: exit %d, want 2", code)
	}
}

func TestPackageScript(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"existing scripts",
			"{\n  \"name\": \"x\",\n  \"scripts\": {\n    \"test\": \"vitest run\",\n    \"build\": \"tsc\"\n  },\n  \"devDependencies\": {\n    \"vitest\": \"^3\"\n  }\n}\n",
			"{\n  \"name\": \"x\",\n  \"scripts\": {\n    \"check:changed\": \"code-intel changed\",\n    \"test\": \"vitest run\",\n    \"build\": \"tsc\"\n  },\n  \"devDependencies\": {\n    \"vitest\": \"^3\"\n  }\n}\n"},
		{"empty scripts",
			"{\n  \"scripts\": {},\n  \"devDependencies\": {\"vitest\": \"^3\"}\n}\n",
			"{\n  \"scripts\": {\n    \"check:changed\": \"code-intel changed\"\n  },\n  \"devDependencies\": {\"vitest\": \"^3\"}\n}\n"},
		{"no scripts",
			"{\n  \"name\": \"x\",\n  \"devDependencies\": {\"vitest\": \"^3\"}\n}\n",
			"{\n  \"scripts\": {\n    \"check:changed\": \"code-intel changed\"\n  },\n  \"name\": \"x\",\n  \"devDependencies\": {\"vitest\": \"^3\"}\n}\n"},
		{"one line",
			`{"scripts":{"test":"vitest run"},"devDependencies":{"vitest":"^3"}}`,
			`{"scripts":{"check:changed": "code-intel changed", "test":"vitest run"},"devDependencies":{"vitest":"^3"}}`},
		{"four-space indent is kept",
			"{\n    \"scripts\": {\n        \"test\": \"vitest run\"\n    },\n    \"devDependencies\": {\"vitest\": \"^3\"}\n}\n",
			"{\n    \"scripts\": {\n        \"check:changed\": \"code-intel changed\",\n        \"test\": \"vitest run\"\n    },\n    \"devDependencies\": {\"vitest\": \"^3\"}\n}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := testhelper.TempDir(t)
			testhelper.Write(t, dir, map[string]string{"package.json": c.in})
			code, out := run(t, dir)
			got := snapshot(t, dir)["package.json"]
			if code != 0 || got != c.want || !strings.Contains(out, "wrote package.json") || !strings.Contains(out, "the rest of the file is unchanged") {
				t.Fatalf("exit %d\n%s\ngot:\n%s\nwant:\n%s", code, out, got, c.want)
			}
			var parsed map[string]any
			if err := json.Unmarshal([]byte(got), &parsed); err != nil {
				t.Fatalf("package.json is no longer valid JSON: %v", err)
			}
			if code, out := run(t, dir); code != 0 || snapshot(t, dir)["package.json"] != c.want || !strings.Contains(out, "kept package.json") {
				t.Errorf("the second run touched package.json\n%s", out)
			}
		})
	}

	// An existing script is left alone, whatever it runs.
	dir := testhelper.TempDir(t)
	own := `{"scripts":{"check:changed":"bash scripts/check-changed.sh","test":"vitest run"},"devDependencies":{"vitest":"^3"}}`
	testhelper.Write(t, dir, map[string]string{"package.json": own})
	if _, out := run(t, dir); snapshot(t, dir)["package.json"] != own || !strings.Contains(out, "kept package.json") {
		t.Errorf("an existing check:changed script was replaced\n%s", out)
	}
}

func TestHookWiring(t *testing.T) {
	goRepo := func(t *testing.T, extra map[string]string) string {
		files := map[string]string{"go.mod": "module m\n"}
		for k, v := range extra {
			files[k] = v
		}
		return testhelper.Repo(t, files)
	}

	t.Run("plain repository gets .githooks and the command to enable it", func(t *testing.T) {
		dir := goRepo(t, nil)
		code, out := run(t, dir)
		hook := snapshot(t, dir)[".githooks/pre-push"]
		if code != 0 || hook != "#!/bin/sh\n"+wiring.HookBlock || !strings.Contains(out, "  git config core.hooksPath .githooks") {
			t.Fatalf("exit %d\n%s\nhook:\n%s", code, out, hook)
		}
		if got := testhelper.Git(t, dir, "config", "--get-regexp", "^core\\.(bare|hookspath)$"); strings.Contains(strings.ToLower(got), "hookspath") {
			t.Errorf("init must not change git config: %s", got)
		}
		if info, err := os.Stat(filepath.Join(dir, ".githooks", "pre-push")); err != nil || (os.PathSeparator == '/' && info.Mode()&0o111 == 0) {
			t.Errorf("the hook must be executable: %v", err)
		}
		if _, out := run(t, dir); snapshot(t, dir)[".githooks/pre-push"] != hook || !strings.Contains(out, "kept .githooks/pre-push") {
			t.Errorf("the second run changed the hook\n%s", out)
		}

		testhelper.Git(t, dir, "config", "core.hooksPath", ".githooks")
		if _, out := run(t, dir); strings.Contains(out, "git config core.hooksPath") {
			t.Errorf("once enabled, the command need not be printed again\n%s", out)
		}
	})

	t.Run("from a subdirectory the files still land at the root", func(t *testing.T) {
		dir := goRepo(t, map[string]string{"internal/x/x.go": "package x\n"})
		code, out := run(t, filepath.Join(dir, "internal", "x"))
		files := snapshot(t, dir)
		if code != 0 || files[profile.DefaultName] == "" || files[".githooks/pre-push"] == "" || files["internal/x/"+profile.DefaultName] != "" {
			t.Errorf("exit %d\n%s\n%v", code, out, files)
		}
	})

	t.Run("an existing .githooks/pre-push keeps its content", func(t *testing.T) {
		dir := goRepo(t, map[string]string{".githooks/pre-push": "#!/bin/sh\necho mine\n"})
		run(t, dir)
		hook := snapshot(t, dir)[".githooks/pre-push"]
		if hook != "#!/bin/sh\n"+wiring.HookBlock+"\necho mine\n" {
			t.Errorf("hook:\n%s", hook)
		}
	})

	t.Run("husky gets the block once, before its own commands", func(t *testing.T) {
		dir := goRepo(t, map[string]string{".husky/pre-push": "npm run lint\n"})
		testhelper.Git(t, dir, "config", "core.hooksPath", ".husky/_")
		code, out := run(t, dir)
		files := snapshot(t, dir)
		hook := files[".husky/pre-push"]
		if code != 0 || hook != wiring.HookBlock+"\nnpm run lint\n" || !strings.Contains(out, "wrote .husky/pre-push") || files[".githooks/pre-push"] != "" {
			t.Fatalf("exit %d\n%s\nhook:\n%s", code, out, hook)
		}
		run(t, dir)
		if again := snapshot(t, dir)[".husky/pre-push"]; again != hook {
			t.Errorf("the second run changed the husky hook:\n%s", again)
		}
	})

	t.Run("husky without a pre-push hook gets one", func(t *testing.T) {
		dir := goRepo(t, map[string]string{".husky/pre-commit": "npm run lint\n"})
		run(t, dir)
		if hook := snapshot(t, dir)[".husky/pre-push"]; !strings.HasPrefix(hook, wiring.HookBegin) {
			t.Errorf("hook:\n%s", hook)
		}
	})

	t.Run("lefthook is printed, not edited", func(t *testing.T) {
		yml := "pre-commit:\n  commands:\n    lint:\n      run: npm run lint\n"
		dir := goRepo(t, map[string]string{"lefthook.yml": yml})
		code, out := run(t, dir)
		files := snapshot(t, dir)
		if code != 0 || files["lefthook.yml"] != yml || files[".githooks/pre-push"] != "" || !strings.Contains(out, "run: code-intel changed") {
			t.Errorf("exit %d\n%s", code, out)
		}
	})

	t.Run("a hooks path set to something else is left alone", func(t *testing.T) {
		dir := goRepo(t, map[string]string{"tools/hooks/pre-commit": "#!/bin/sh\n"})
		testhelper.Git(t, dir, "config", "core.hooksPath", "tools/hooks")
		code, out := run(t, dir)
		files := snapshot(t, dir)
		if code != 0 || files[".githooks/pre-push"] != "" || files["tools/hooks/pre-push"] != "" {
			t.Fatalf("a hook was written: exit %d\n%s", code, out)
		}
		if !strings.Contains(out, "so no hook was written") || !strings.Contains(out, wiring.HookBegin) || !strings.Contains(out, "code-intel changed </dev/null || exit $?") {
			t.Errorf("the block to add must be printed\n%s", out)
		}
	})

	t.Run("outside a repository the profile is written and the hook is skipped", func(t *testing.T) {
		dir := testhelper.TempDir(t)
		testhelper.Write(t, dir, map[string]string{"go.mod": "module m\n"})
		code, out := run(t, dir)
		if code != 0 || !strings.Contains(out, "not a git repository") || snapshot(t, dir)[".githooks/pre-push"] != "" {
			t.Errorf("exit %d\n%s", code, out)
		}
	})
}

func TestDocsBlock(t *testing.T) {
	dir := testhelper.TempDir(t)
	testhelper.Write(t, dir, map[string]string{
		"go.mod":    "module m\n",
		"CLAUDE.md": "# CLAUDE.md\n\nGuidance.\n\n## Build\n\ngo build\n",
		"AGENTS.md": "# Agents\n",
		"README.md": "# Readme\n",
	})
	code, out := run(t, dir)
	files := snapshot(t, dir)
	if code != 0 || !strings.HasPrefix(files["CLAUDE.md"], "# CLAUDE.md\n\n"+wiring.DocsBegin+"\n## Essential commands\n") ||
		!strings.HasSuffix(files["CLAUDE.md"], wiring.DocsEnd+"\n\nGuidance.\n\n## Build\n\ngo build\n") {
		t.Fatalf("exit %d\n%s\n%s", code, out, files["CLAUDE.md"])
	}
	if !strings.Contains(files["CLAUDE.md"], "```sh\ncode-intel changed\n```") || !strings.Contains(files["CLAUDE.md"], "```sh\ncode-intel changed --print\n```") {
		t.Errorf("the block must hold both literal commands:\n%s", files["CLAUDE.md"])
	}
	if !wiring.HasDocsBlock(files["AGENTS.md"]) || wiring.HasDocsBlock(files["README.md"]) {
		t.Error("AGENTS.md gets the block; README.md does not")
	}
	if !strings.Contains(out, "wrote CLAUDE.md") || !strings.Contains(out, "wrote AGENTS.md") {
		t.Errorf("every file written must be printed\n%s", out)
	}
	_, out = run(t, dir)
	if !reflect.DeepEqual(snapshot(t, dir), files) || !strings.Contains(out, "kept CLAUDE.md") {
		t.Errorf("the second run changed files\n%s", out)
	}
}

func TestHookPlacement(t *testing.T) {
	goRepo := func(t *testing.T, hook string) string {
		return testhelper.Repo(t, map[string]string{"go.mod": "module m\n", ".githooks/pre-push": hook})
	}

	t.Run("the block goes before an exec line, so it is not dead code", func(t *testing.T) {
		dir := goRepo(t, "#!/bin/sh\n# run lefthook\nexec lefthook run pre-push \"$@\"\n")
		if code, out := run(t, dir); code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		hook := snapshot(t, dir)[".githooks/pre-push"]
		want := "#!/bin/sh\n# run lefthook\n" + wiring.HookBlock + "\nexec lefthook run pre-push \"$@\"\n"
		if hook != want {
			t.Fatalf("hook:\n%s\nwant:\n%s", hook, want)
		}
		if _, out := run(t, dir); snapshot(t, dir)[".githooks/pre-push"] != hook || !strings.Contains(out, "kept .githooks/pre-push") {
			t.Errorf("the second run changed the hook\n%s", out)
		}
	})

	t.Run("a block appended by an older init moves to the top", func(t *testing.T) {
		dir := goRepo(t, "#!/bin/sh\nexec other-hook\n\n"+wiring.HookBegin+"\nold body\n"+wiring.HookEnd+"\n")
		run(t, dir)
		hook := snapshot(t, dir)[".githooks/pre-push"]
		if !strings.HasPrefix(hook, "#!/bin/sh\n"+wiring.HookBlock) || strings.Contains(hook, "old body") || strings.Count(hook, wiring.HookBegin) != 1 || !strings.Contains(hook, "exec other-hook") {
			t.Errorf("hook:\n%s", hook)
		}
	})

	for name, hook := range map[string]string{
		"a hook in another language is refused": "#!/usr/bin/env python3\nimport sys\nsys.exit(0)\n",
		"an orphan start marker is refused":     "#!/bin/sh\n" + wiring.HookBegin + "\nmy own line that must survive\n",
		"an orphan end marker is refused":       "#!/bin/sh\nmy own line\n" + wiring.HookEnd + "\n",
		"two blocks are refused":                "#!/bin/sh\n" + wiring.HookBlock + "mine\n" + wiring.HookBlock,
	} {
		t.Run(name, func(t *testing.T) {
			dir := goRepo(t, hook)
			code, out := run(t, dir)
			if code != 1 || snapshot(t, dir)[".githooks/pre-push"] != hook {
				t.Fatalf("the hook must be left exactly as it was and init must exit 1: exit %d\n%s\nhook now:\n%s", code, out, snapshot(t, dir)[".githooks/pre-push"])
			}
			if !strings.Contains(out, "was not edited") || !strings.Contains(out, strings.TrimRight(wiring.HookBlock, "\n")) {
				t.Errorf("the reason and the block to paste must be printed\n%s", out)
			}
			// And a second run still does no damage.
			run(t, dir)
			if snapshot(t, dir)[".githooks/pre-push"] != hook {
				t.Errorf("a second run changed the hook")
			}
		})
	}
}

func TestDocsOrphanMarkerIsRefused(t *testing.T) {
	dir := testhelper.TempDir(t)
	claude := "# CLAUDE.md\n\n" + wiring.DocsBegin + "\nmy own guidance that must survive\n"
	testhelper.Write(t, dir, map[string]string{"go.mod": "module m\n", "CLAUDE.md": claude})
	for i := 0; i < 2; i++ {
		code, out := run(t, dir)
		if got := snapshot(t, dir)["CLAUDE.md"]; got != claude || code != 1 || !strings.Contains(out, "CLAUDE.md was not edited") {
			t.Fatalf("run %d: exit %d\n%s\nCLAUDE.md now:\n%s", i, code, out, got)
		}
	}
}
