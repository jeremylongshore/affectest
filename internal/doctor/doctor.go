// Package doctor is `code-intel doctor`: is the profile valid, can every
// rule do its job here, and is the check wired in?
package doctor

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/gitx"
	"github.com/jeremylongshore/code-intel/internal/profile"
	"github.com/jeremylongshore/code-intel/internal/runner"
	"github.com/jeremylongshore/code-intel/internal/selecting"
	"github.com/jeremylongshore/code-intel/internal/wiring"
)

// Usage is printed by --help and after a bad argument.
const Usage = `usage: code-intel doctor [--json]

Reports whether the profile is valid, whether each rule can work on this
machine, and whether the pre-push hook and the documentation block are in
place. Exits 0 when the profile is valid and every rule is usable, else 1.

  --json  print one JSON object instead of text
`

// Options is everything the command takes from its surroundings.
type Options struct {
	Args     []string
	Dir      string
	Env      []string
	Stdout   io.Writer
	Stderr   io.Writer
	Version  string
	LookPath func(string) (string, error) // replaces exec.LookPath (tests)
}

// Check is one fact about a rule.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Rule is what doctor found out about one rule.
type Rule struct {
	Name    string  `json:"name"`
	Backend string  `json:"backend"`
	Usable  bool    `json:"usable"`
	Checks  []Check `json:"checks"`
}

// Report is the whole result; its JSON field names are stable.
type Report struct {
	Version      string            `json:"version"`
	Root         string            `json:"root"`
	ProfilePath  string            `json:"profile_path"`
	ProfileFound bool              `json:"profile_found"`
	ProfileValid bool              `json:"profile_valid"`
	Problems     []profile.Problem `json:"problems"`
	Rules        []Rule            `json:"rules"`
	HookWired    bool              `json:"hook_wired"`
	HookDetail   string            `json:"hook_detail"`
	DocsBlock    map[string]bool   `json:"docs_block"`
	OK           bool              `json:"ok"`
}

// Run executes the command and returns its exit code.
func Run(o Options) int {
	asJSON := false
	for _, a := range o.Args {
		switch a {
		case "--json":
			asJSON = true
		case "-h", "--help":
			fmt.Fprint(o.Stdout, Usage)
			return 0
		default:
			fmt.Fprintf(o.Stderr, "code-intel doctor: unknown argument: %s\n%s", a, Usage)
			return 2
		}
	}
	r := Examine(o)
	if asJSON {
		data, _ := json.MarshalIndent(r, "", "  ")
		fmt.Fprintln(o.Stdout, string(data))
	} else {
		r.print(o.Stdout)
	}
	if r.OK {
		return 0
	}
	return 1
}

// Examine gathers the report without printing it.
func Examine(o Options) Report {
	lookPath := o.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	r := Report{Version: o.Version, Root: o.Dir, Problems: []profile.Problem{}, Rules: []Rule{}, DocsBlock: map[string]bool{}}
	repo, repoErr := gitx.Open(o.Dir, o.Env)
	env := gitx.ScrubEnv(o.Env)
	if repoErr == nil {
		r.Root, env = repo.Root, repo.Env()
	}

	r.ProfilePath = filepath.Join(r.Root, profile.DefaultName)
	prof, _, problems, err := profile.Load(r.ProfilePath)
	switch {
	case err != nil:
		r.Problems = append(r.Problems, profile.Problem{Path: "$", Message: "cannot read the profile: " + err.Error()})
	default:
		r.ProfileFound = true
		r.ProfileValid = len(problems) == 0
		r.Problems = append(r.Problems, problems...)
	}

	r.OK = r.ProfileValid
	if prof != nil {
		probe := &runner.Runner{Dir: r.Root, Env: env}
		for _, rule := range prof.Rules {
			report := examineRule(rule, r.Root, probe, lookPath)
			r.Rules = append(r.Rules, report)
			r.OK = r.OK && report.Usable
		}
	}

	r.HookWired, r.HookDetail = hook(r.Root, repo)
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		if data, err := os.ReadFile(filepath.Join(r.Root, name)); err == nil {
			r.DocsBlock[name] = wiring.HasDocsBlock(string(data))
		}
	}
	return r
}

func examineRule(rule profile.Rule, root string, probe *runner.Runner, lookPath func(string) (string, error)) Rule {
	report := Rule{Name: rule.Name, Backend: rule.Backend, Usable: true, Checks: []Check{}}
	add := func(name string, ok bool, detail string) {
		report.Checks = append(report.Checks, Check{name, ok, detail})
		report.Usable = report.Usable && ok
	}
	_, known := profile.Placeholders[rule.Backend]
	add("backend", known, map[bool]string{true: "known", false: fmt.Sprintf("unknown backend %q", rule.Backend)}[known])

	switch rule.Backend {
	case profile.JSWorkspace:
		for _, pattern := range rule.PackageRoots {
			packages := 0
			for _, dir := range selecting.PackageDirs(root, []string{pattern}) {
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "package.json")); err == nil {
					packages++
				}
			}
			add("package root "+pattern, packages > 0, fmt.Sprintf("%d package(s) with a package.json", packages))
		}
	case profile.GoPackages:
		path, err := lookPath("go")
		if err != nil {
			path = "go is not on PATH, so every Go change would run the full suite"
		}
		add("go on PATH", err == nil, path)
	}
	for _, argv := range rule.Requires {
		err := probe.Probe(argv)
		detail := "passed"
		if err != nil {
			detail = "failed (" + err.Error() + "), so every change under this rule would run the full suite"
		}
		add("requires "+runner.Quote(argv), err == nil, detail)
	}
	return report
}

// hook looks for the check in the places a pre-push hook can live. A hook
// file counts only when the current code-intel block is its first command;
// lefthook.yml, which init does not edit, counts when it mentions the check.
func hook(root string, repo *gitx.Repo) (bool, string) {
	// inspect returns found=false when the file is absent or has nothing to
	// do with code-intel, so the search goes on to the next place.
	inspect := func(path, name string) (found, wired bool, detail string) {
		data, err := os.ReadFile(path)
		if err != nil {
			return false, false, ""
		}
		content := string(data)
		ok, why := wiring.HookFirst(content)
		if ok {
			return true, true, name + " " + why
		}
		if !strings.Contains(content, wiring.HookBegin) && !strings.Contains(content, wiring.HookEnd) && !wiring.MentionsCheck(content) {
			return false, false, ""
		}
		return true, false, name + ": " + why + "; run: code-intel init"
	}
	if found, wired, detail := inspect(filepath.Join(root, ".husky", "pre-push"), ".husky/pre-push"); found {
		return wired, detail
	}
	if data, err := os.ReadFile(filepath.Join(root, "lefthook.yml")); err == nil && wiring.MentionsCheck(string(data)) {
		return true, "lefthook.yml mentions the check"
	}
	if repo == nil {
		return false, "not a git repository"
	}
	hooks, err := repo.HooksDir()
	if err != nil {
		return false, "git could not say where hooks live: " + err.Error()
	}
	if found, wired, detail := inspect(filepath.Join(hooks, "pre-push"), display(root, hooks)+"/pre-push"); found {
		return wired, detail
	}
	if _, wired, _ := inspect(filepath.Join(root, ".githooks", "pre-push"), ".githooks/pre-push"); wired {
		return false, ".githooks/pre-push runs the check, but git reads hooks from " + display(root, hooks) + "; run: git config core.hooksPath .githooks"
	}
	return false, "no pre-push hook runs the check; run: code-intel init"
}

func display(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		if resolvedRoot, e1 := filepath.EvalSymlinks(root); e1 == nil {
			if resolved, e2 := filepath.EvalSymlinks(path); e2 == nil {
				if rel2, e3 := filepath.Rel(resolvedRoot, resolved); e3 == nil && !strings.HasPrefix(rel2, "..") {
					return filepath.ToSlash(rel2)
				}
			}
		}
		return path
	}
	return filepath.ToSlash(rel)
}

func (r Report) print(w io.Writer) {
	mark := func(ok bool) string {
		if ok {
			return "ok  "
		}
		return "FAIL"
	}
	fmt.Fprintf(w, "code-intel %s (%s/%s)\n", r.Version, runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(w, "repository: %s\n", r.Root)
	switch {
	case !r.ProfileFound:
		fmt.Fprintf(w, "%s profile: %s not found; run: code-intel init\n", mark(false), r.ProfilePath)
	case !r.ProfileValid:
		fmt.Fprintf(w, "%s profile: %s has %d problem(s)\n", mark(false), r.ProfilePath, len(r.Problems))
	default:
		fmt.Fprintf(w, "%s profile: %s is valid\n", mark(true), r.ProfilePath)
	}
	if r.ProfileFound {
		for _, p := range r.Problems {
			fmt.Fprintf(w, "       %s\n", p)
		}
	}
	for _, rule := range r.Rules {
		fmt.Fprintf(w, "%s rule %q (%s)\n", mark(rule.Usable), rule.Name, rule.Backend)
		for _, c := range rule.Checks {
			fmt.Fprintf(w, "       %s %s: %s\n", strings.TrimSpace(mark(c.OK)), c.Name, c.Detail)
		}
	}
	note := func(ok bool) string {
		if ok {
			return "ok  "
		}
		return "note"
	}
	fmt.Fprintf(w, "%s pre-push hook: %s\n", note(r.HookWired), r.HookDetail)
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		if present, exists := r.DocsBlock[name]; exists {
			detail := "has the Essential commands block"
			if !present {
				detail = "has no Essential commands block; run: code-intel init"
			}
			fmt.Fprintf(w, "%s %s: %s\n", note(present), name, detail)
		}
	}
	if r.OK {
		fmt.Fprintln(w, "result: the profile is valid and every rule is usable")
	} else {
		fmt.Fprintln(w, "result: not ready; see FAIL above")
	}
}
