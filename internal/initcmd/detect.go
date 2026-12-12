package initcmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/glob"
	"github.com/jeremylongshore/code-intel/internal/profile"
)

// manifest is the part of package.json that detection reads.
type manifest struct {
	Scripts         map[string]string `json:"scripts"`
	Workspaces      json.RawMessage   `json:"workspaces"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

func (m *manifest) has(dep string) bool {
	_, a := m.Dependencies[dep]
	_, b := m.DevDependencies[dep]
	return a || b
}

// packageManager is how a JavaScript repository runs its scripts and tools.
type packageManager struct {
	name   string
	script func(name string) []string // run a package.json script
	tool   []string                   // prefix that runs an installed tool without downloading it
}

func detectPackageManager(root string) packageManager {
	switch {
	case exists(root, "pnpm-lock.yaml"):
		return packageManager{"pnpm", func(s string) []string { return []string{"pnpm", "-s", s} }, []string{"pnpm", "exec"}}
	case exists(root, "yarn.lock"):
		return packageManager{"yarn", func(s string) []string { return []string{"yarn", s} }, []string{"yarn"}}
	case exists(root, "bun.lock"), exists(root, "bun.lockb"):
		return packageManager{"bun", func(s string) []string { return []string{"bun", "run", s} }, []string{"bunx", "--no-install"}}
	}
	return packageManager{"npm", func(s string) []string { return []string{"npm", "run", s} }, []string{"npx", "--no-install"}}
}

var (
	defaultIgnore = []string{"*.md", "docs/**", "000-docs/**", ".beads/**", "LICENSE"}
	// Always full: CI, the profile itself and the hooks that run it.
	commonTriggers = []string{".github/**", profile.DefaultName, ".husky/**", ".githooks/**", "lefthook.yml"}
	jsTriggers     = []string{"package.json", "package-lock.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "yarn.lock",
		"bun.lock", "bun.lockb", ".npmrc", "tsconfig*.json", "vitest.config.*", "vitest.workspace.*", "jest.config.*",
		"eslint.config.*", ".eslintrc*"}
	goTriggers = []string{"go.mod", "go.sum", "go.work", "go.work.sum"}
	pyTriggers = []string{"pyproject.toml", "pytest.ini", "setup.cfg", "setup.py", "tox.ini", "requirements*.txt",
		"uv.lock", "poetry.lock", "**/conftest.py"}
	jsSources = []string{"**/*.ts", "**/*.tsx", "**/*.mts", "**/*.cts", "**/*.js", "**/*.jsx", "**/*.mjs", "**/*.cjs"}
)

// detect builds a starter profile from the files at the repository root. The
// notes say what it could not work out; they are printed for the user.
func detect(root string) (*profile.Profile, []string, error) {
	p := &profile.Profile{Version: 1, Base: profile.DefaultBase, Ignore: defaultIgnore}
	var notes []string
	p.FullTriggers = append(p.FullTriggers, commonTriggers...)

	if exists(root, "package.json") {
		var m manifest
		data, err := os.ReadFile(filepath.Join(root, "package.json"))
		if err == nil {
			err = json.Unmarshal(data, &m)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read package.json: %v", err)
		}
		pm := detectPackageManager(root)
		p.FullTriggers = append(p.FullTriggers, jsTriggers...)
		var build [][]string
		if _, ok := m.Scripts["build"]; ok {
			build = [][]string{pm.script("build")}
			p.Full.Build = build
		}
		runner := ""
		for _, name := range []string{"vitest", "jest"} {
			if runner == "" && m.has(name) {
				runner = name
			}
		}
		switch {
		case m.Scripts["test"] != "":
			p.Full.Run = append(p.Full.Run, pm.script("test"))
		case runner == "vitest":
			p.Full.Run = append(p.Full.Run, with(pm.tool, "vitest", "run"))
		case runner == "jest":
			p.Full.Run = append(p.Full.Run, with(pm.tool, "jest"))
		default:
			notes = append(notes, "package.json has no test script, so no JavaScript command was added to the full suite")
		}

		roots, rootNotes := workspaceRoots(root, m.Workspaces)
		notes = append(notes, rootNotes...)
		switch {
		case len(roots) > 0:
			rule := profile.Rule{Name: "workspace packages", Backend: profile.JSWorkspace, PackageRoots: roots, Build: build}
			for _, r := range roots {
				rule.Match = appendNew(rule.Match, matchFor(r))
			}
			switch {
			case runner == "vitest":
				rule.Run = [][]string{with(pm.tool, "vitest", "run", "--passWithNoTests", "{dirs}")}
			case runner == "jest":
				rule.Run = [][]string{with(pm.tool, "jest", "--passWithNoTests", "{dirs}")}
			case pm.name == "pnpm":
				rule.Run = [][]string{{"pnpm", "{filters}", "test"}}
			}
			if rule.Run == nil {
				notes = append(notes, "a workspace was found, but there is no root vitest or jest and "+pm.name+
					" has no per-package test command this tool knows; add a js-workspace rule by hand")
			} else {
				p.Rules = append(p.Rules, rule)
			}
		case runner == "vitest":
			p.Rules = append(p.Rules, profile.Rule{Name: "tests related to changed files", Match: jsSources, Backend: profile.Paths,
				Run: [][]string{with(pm.tool, "vitest", "related", "--run", "{files}")}})
		case runner == "jest":
			p.Rules = append(p.Rules, profile.Rule{Name: "tests related to changed files", Match: jsSources, Backend: profile.Paths,
				Run: [][]string{with(pm.tool, "jest", "--findRelatedTests", "{files}")}})
		default:
			notes = append(notes, "no workspace and no vitest or jest dependency: every JavaScript change runs the full suite")
		}
	}

	if exists(root, "go.mod") {
		p.FullTriggers = append(p.FullTriggers, goTriggers...)
		p.Full.Run = append(p.Full.Run, []string{"go", "test", "./..."})
		p.Rules = append(p.Rules, profile.Rule{Name: "go packages", Match: []string{"**/*.go", "**/testdata/**"},
			Backend: profile.GoPackages, Run: [][]string{{"go", "test", "{packages}"}}})
	}

	if exists(root, "pyproject.toml") || exists(root, "pytest.ini") || exists(root, "setup.cfg") {
		p.FullTriggers = append(p.FullTriggers, pyTriggers...)
		p.Full.Run = append(p.Full.Run, []string{"pytest"})
		p.Rules = append(p.Rules, profile.Rule{Name: "python tests affected since the last run", Match: []string{"**/*.py"},
			Backend:  profile.Paths,
			Requires: [][]string{{"python", "-c", "import testmon"}},
			Run:      [][]string{{"pytest", "--testmon"}}})
	}

	if len(p.Full.Run) == 0 {
		return nil, notes, errors.New("no full-suite command could be worked out (looked for a package.json test script, go.mod, pyproject.toml, pytest.ini and setup.cfg); write " + profile.DefaultName + " by hand, see the README")
	}
	return p, notes, nil
}

// workspaceRoots reads the workspace package patterns from pnpm-workspace.yaml
// or the package.json "workspaces" field.
func workspaceRoots(root string, field json.RawMessage) ([]string, []string) {
	var raw []string
	if data, err := os.ReadFile(filepath.Join(root, "pnpm-workspace.yaml")); err == nil {
		raw = pnpmPackages(string(data))
	} else if len(field) > 0 {
		var object struct {
			Packages []string `json:"packages"`
		}
		if json.Unmarshal(field, &raw) != nil && json.Unmarshal(field, &object) == nil {
			raw = object.Packages
		}
	}
	var roots, notes []string
	for _, r := range raw {
		r = strings.TrimSuffix(strings.TrimPrefix(r, "./"), "/")
		if err := glob.Validate(r); err != nil {
			notes = append(notes, fmt.Sprintf("workspace pattern %q was left out of package_roots: %v", r, err))
			continue
		}
		roots = appendNew(roots, r)
	}
	return roots, notes
}

// pnpmPackages reads the "packages:" list of a pnpm-workspace.yaml. It handles
// the block and the inline list form, which is all that file needs; the
// standard library has no YAML reader.
func pnpmPackages(yaml string) []string {
	var out []string
	inList := false
	for _, line := range strings.Split(yaml, "\n") {
		line = strings.TrimRight(line, "\r")
		if i := strings.Index(line, " #"); i >= 0 {
			line = line[:i]
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" || strings.HasPrefix(trimmed, "#"):
		case strings.HasPrefix(line, "packages:"):
			inList = true
			inline := strings.TrimSpace(strings.TrimPrefix(line, "packages:"))
			if strings.HasPrefix(inline, "[") {
				for _, item := range strings.Split(strings.Trim(inline, "[]"), ",") {
					if item = unquote(item); item != "" {
						out = append(out, item)
					}
				}
				inList = false
			}
		case inList && strings.HasPrefix(trimmed, "- "):
			out = append(out, unquote(strings.TrimPrefix(trimmed, "- ")))
		case line[0] != ' ' && line[0] != '\t':
			inList = false
		}
	}
	return out
}

func unquote(s string) string { return strings.Trim(strings.TrimSpace(s), `'"`) }

// matchFor turns a package-root pattern into the pattern for the files under
// it: everything below its fixed leading directories.
func matchFor(root string) string {
	var fixed []string
	for _, seg := range strings.Split(root, "/") {
		if seg == "**" || glob.HasWildcard(seg) {
			break
		}
		fixed = append(fixed, seg)
	}
	return strings.Join(append(fixed, "**"), "/")
}

func with(prefix []string, args ...string) []string {
	return append(append([]string{}, prefix...), args...)
}

func appendNew(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func exists(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
	return err == nil
}
