// Package selecting turns a list of changed files into the commands to run.
// It never narrows on a weak answer: anything it cannot place or resolve
// becomes the full suite, with the reason.
package selecting

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/glob"
	"github.com/jeremylongshore/code-intel/internal/profile"
)

// Verdicts.
const (
	None     = "none"
	Narrowed = "narrowed"
	Full     = "full"
)

// Exec starts the commands a selection depends on. The real one is
// runner.Runner; tests substitute their own.
type Exec interface {
	// Probe runs a rule's requires command; an error means "not usable".
	Probe(argv []string) error
	// Output runs a selector command and returns its stdout.
	Output(argv []string, extraEnv ...string) ([]byte, error)
}

// Options says where the repository is and how to run helper commands.
type Options struct {
	Root   string   // absolute path of the repository root
	Exec   Exec     // required when a rule has requires or uses go-packages
	GoList []string // replaces "go list -json ./..." (tests)
}

// RuleResult says what one rule selected.
type RuleResult struct {
	Name     string
	Selected string
}

// Selection is the decision for one set of changed files.
type Selection struct {
	Verdict string
	Reason  string       // set for none and full
	Rules   []RuleResult // set for narrowed
	Build   [][]string
	Run     [][]string
}

// Commands is everything that would run, in order: builds, then tests.
func (s Selection) Commands() [][]string {
	return append(append([][]string{}, s.Build...), s.Run...)
}

// Detail is a one-line summary for the log.
func (s Selection) Detail() string {
	if s.Verdict != Narrowed {
		return s.Reason
	}
	parts := make([]string, len(s.Rules))
	for i, r := range s.Rules {
		parts[i] = r.Name + ": " + r.Selected
	}
	return strings.Join(parts, "; ")
}

// Select applies the profile to the changed files. fullReason, when not
// empty, is a reason found before selection (no merge base, git failed) that
// already forces the full suite.
func Select(p *profile.Profile, files []string, fullReason string, o Options) Selection {
	reason := fullReason
	fail := func(why string) {
		if reason == "" {
			reason = why
		}
	}
	buckets := make([][]string, len(p.Rules))
	files = sortedUnique(files)
	for _, f := range files {
		switch {
		case glob.MatchAny(p.Ignore, f):
		case glob.MatchAny(p.FullTriggers, f):
			fail(f + " can affect any test")
		default:
			if i := firstRule(p.Rules, f); i >= 0 {
				buckets[i] = append(buckets[i], f)
			} else {
				fail(f + " is not covered by any rule")
			}
		}
	}

	sel := Selection{Verdict: Narrowed}
	for i, rule := range p.Rules {
		if reason != "" {
			break
		}
		if len(buckets[i]) == 0 {
			continue
		}
		selected, run, why := evaluate(rule, buckets[i], o)
		if why != "" {
			fail(why)
			break
		}
		sel.Rules = append(sel.Rules, RuleResult{rule.Name, selected})
		sel.Build = appendUnique(sel.Build, rule.Build)
		sel.Run = appendUnique(sel.Run, run)
	}

	switch {
	case reason != "":
		return Selection{Verdict: Full, Reason: reason, Build: appendUnique(nil, p.Full.Build), Run: appendUnique(nil, p.Full.Run)}
	case len(sel.Rules) == 0:
		return Selection{Verdict: None, Reason: fmt.Sprintf("%d changed path(s), none can change a test result", len(files))}
	}
	return sel
}

// evaluate runs one rule's backend. A non-empty why means the full suite.
func evaluate(rule profile.Rule, files []string, o Options) (selected string, run [][]string, why string) {
	for _, probe := range rule.Requires {
		if o.Exec == nil || o.Exec.Probe(probe) != nil {
			return "", nil, fmt.Sprintf("rule %s: %s failed", rule.Name, strings.Join(probe, " "))
		}
	}
	switch rule.Backend {
	case profile.Paths:
		return selectPaths(rule, files, o)
	case profile.Beside:
		return selectBeside(rule, files, o)
	case profile.JSWorkspace:
		return selectWorkspace(rule, files, o)
	case profile.GoPackages:
		return selectGo(rule, files, o)
	}
	return "", nil, fmt.Sprintf("rule %s: unknown backend %q", rule.Name, rule.Backend)
}

// selectPaths: any matching file runs the rule's commands. {files} expands to
// the matching files. A related-test finder cannot be asked about a file that
// no longer exists, so a deleted file under a {files} rule is a full run.
func selectPaths(rule profile.Rule, files []string, o Options) (string, [][]string, string) {
	if usesPlaceholder(rule, "{files}") {
		for _, f := range files {
			if !exists(o.Root, f) {
				return "", nil, fmt.Sprintf("%s does not exist, so rule %s cannot find the tests related to it", f, rule.Name)
			}
		}
	}
	shown := files
	extra := ""
	if len(shown) > 8 {
		shown, extra = shown[:8], fmt.Sprintf(" (+%d more)", len(files)-8)
	}
	return strings.Join(shown, " ") + extra, expandAll(rule, map[string][]string{"{files}": argPaths(files)}), ""
}

// argPaths prepares repository paths for use as arguments. A path that
// starts with "-" (a file named "--config=evil.ts") would be read as an
// option, so it is passed as "./<path>", which names the same file.
func argPaths(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		if strings.HasPrefix(p, "-") {
			p = "./" + p
		}
		out[i] = p
	}
	return out
}

// optionLike returns a reason when a name about to be expanded into a
// command starts with "-": unlike a path, a package name has no harmless
// spelling that keeps it from being read as an option.
func optionLike(rule, kind string, names []string) string {
	for _, n := range names {
		if strings.HasPrefix(n, "-") {
			return fmt.Sprintf("rule %s: %s %q starts with \"-\", so it would be read as an option", rule, kind, n)
		}
	}
	return ""
}

func firstRule(rules []profile.Rule, f string) int {
	for i, r := range rules {
		if glob.MatchAny(r.Match, f) {
			return i
		}
	}
	return -1
}

func usesPlaceholder(rule profile.Rule, name string) bool {
	for _, cmd := range append(append([][]string{}, rule.Run...), rule.Also...) {
		for _, a := range cmd {
			if a == name {
				return true
			}
		}
	}
	return false
}

// expand replaces each argv element that is exactly a placeholder with its values.
func expand(cmd []string, values map[string][]string) []string {
	out := make([]string, 0, len(cmd))
	for _, a := range cmd {
		if v, ok := values[a]; ok {
			out = append(out, v...)
		} else {
			out = append(out, a)
		}
	}
	return out
}

// expandAll expands a rule's run commands, then its also commands.
func expandAll(rule profile.Rule, values map[string][]string) [][]string {
	var out [][]string
	for _, cmd := range append(append([][]string{}, rule.Run...), rule.Also...) {
		out = append(out, expand(cmd, values))
	}
	return out
}

func appendUnique(list, more [][]string) [][]string {
	for _, cmd := range more {
		dup := false
		for _, have := range list {
			if strings.Join(have, "\x00") == strings.Join(cmd, "\x00") {
				dup = true
				break
			}
		}
		if !dup {
			list = append(list, cmd)
		}
	}
	return list
}

func sortedUnique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func exists(root, rel string) bool {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}
