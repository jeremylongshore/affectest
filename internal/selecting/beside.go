package selecting

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/profile"
)

// selectBeside: each changed file selects the tests its candidate templates
// name. A changed file that is itself shaped like a candidate (and exists) is
// its own test. A file with no existing test is a full run.
func selectBeside(rule profile.Rule, files []string, o Options) (string, [][]string, string) {
	chosen := map[string]bool{}
	for _, f := range files {
		found := false
		if exists(o.Root, f) && isCandidateTarget(rule.Candidates, f) {
			chosen[f], found = true, true
		}
		for _, tmpl := range rule.Candidates {
			if c := candidate(tmpl, f); c != f && exists(o.Root, c) {
				chosen[c], found = true, true
			}
		}
		if !found {
			return "", nil, f + " has no test beside it"
		}
	}
	tests := make([]string, 0, len(chosen))
	for t := range chosen {
		tests = append(tests, t)
	}
	sort.Strings(tests)

	args := argPaths(tests)
	var run [][]string
	for _, cmd := range append(append([][]string{}, rule.Run...), rule.Also...) {
		if !containsArg(cmd, "{test}") {
			run = append(run, expand(cmd, map[string][]string{"{tests}": args}))
			continue
		}
		for _, t := range args {
			run = append(run, expand(cmd, map[string][]string{"{test}": {t}}))
		}
	}
	return strings.Join(tests, " "), run, ""
}

// candidate fills a template for one changed file: {dir} its directory,
// {base} its file name, {stem} the name without the last extension, {ext}
// the last extension with its dot.
func candidate(tmpl, file string) string {
	base := path.Base(file)
	ext := path.Ext(base)
	if ext == base { // a dotfile such as .env has no extension
		ext = ""
	}
	r := strings.NewReplacer("{dir}", path.Dir(file), "{base}", base, "{stem}", strings.TrimSuffix(base, ext), "{ext}", ext)
	return path.Clean(r.Replace(tmpl))
}

// isCandidateTarget reports whether file has the shape some template produces,
// i.e. it is a test in its own right ("scripts/test-foo.sh" for the template
// "{dir}/test-{base}").
func isCandidateTarget(templates []string, file string) bool {
	for _, tmpl := range templates {
		pattern := regexp.QuoteMeta(tmpl)
		pattern = strings.ReplaceAll(pattern, `\{dir\}/`, `(?:.+/)?`)
		pattern = strings.NewReplacer(`\{dir\}`, `.+`, `\{base\}`, `[^/]+`, `\{stem\}`, `[^/]+?`, `\{ext\}`, `(?:\.[^./]*)?`).Replace(pattern)
		if re, err := regexp.Compile("^" + pattern + "$"); err == nil && re.MatchString(file) {
			return true
		}
	}
	return false
}

func containsArg(cmd []string, arg string) bool {
	for _, a := range cmd {
		if a == arg {
			return true
		}
	}
	return false
}
