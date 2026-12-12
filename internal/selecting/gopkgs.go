package selecting

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/profile"
)

// DefaultGoList is the selector the go-packages backend runs.
var DefaultGoList = []string{"go", "list", "-json", "./..."}

type goPackage struct {
	ImportPath   string
	Dir          string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

// selectGo: the packages that own the changed files plus every package that
// imports them, directly or not, in code or in tests.
func selectGo(rule profile.Rule, files []string, o Options) (string, [][]string, string) {
	argv := o.GoList
	if len(argv) == 0 {
		argv = DefaultGoList
	}
	if o.Exec == nil {
		return "", nil, fmt.Sprintf("rule %s: go list could not be run", rule.Name)
	}
	// GOPROXY=off: listing packages must not download anything. A module that
	// is missing from the cache then fails the listing, which is a full run.
	out, err := o.Exec.Output(argv, "GOPROXY=off")
	if err != nil {
		return "", nil, fmt.Sprintf("rule %s: go list failed: %v", rule.Name, err)
	}
	byDir := map[string]*goPackage{}  // slash path relative to the root
	byPath := map[string]*goPackage{} // import path
	root := realPath(o.Root)
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		p := &goPackage{}
		if err := dec.Decode(p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", nil, fmt.Sprintf("rule %s: go list output could not be read", rule.Name)
		}
		rel, err := filepath.Rel(root, realPath(p.Dir))
		if err != nil || p.ImportPath == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue // not a package of this repository
		}
		byDir[filepath.ToSlash(rel)] = p
		byPath[p.ImportPath] = p
	}
	if len(byPath) == 0 {
		return "", nil, fmt.Sprintf("rule %s: go list reported no packages", rule.Name)
	}

	selected := map[string]bool{}
	var queue []string
	for _, f := range files {
		// Climb to the nearest listed package, but never out of a nested
		// module: go list at the root does not list its packages, so an
		// ancestor package of the root module would be selected instead.
		dir := path.Dir(f)
		for byDir[dir] == nil && dir != "." {
			if exists(o.Root, dir+"/go.mod") {
				return "", nil, fmt.Sprintf("%s is inside %s, which has its own go.mod; go list at the repository root does not cover it", f, dir)
			}
			dir = path.Dir(dir)
		}
		switch path.Base(f) {
		case "go.mod", "go.sum", "go.work", "go.work.sum":
			// Also catches a nested module that was deleted, go.mod and all.
			return "", nil, f + " is a Go module file; the packages it affects cannot be read from go list"
		}
		p := byDir[dir]
		if p == nil {
			return "", nil, f + " is not inside any Go package"
		}
		if !selected[p.ImportPath] {
			selected[p.ImportPath] = true
			queue = append(queue, p.ImportPath)
		}
	}

	importers := map[string][]string{}
	for _, p := range byPath {
		for _, imports := range [][]string{p.Imports, p.TestImports, p.XTestImports} {
			for _, imp := range imports {
				if byPath[imp] != nil {
					importers[imp] = append(importers[imp], p.ImportPath)
				}
			}
		}
	}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		for _, imp := range importers[next] {
			if !selected[imp] {
				selected[imp] = true
				queue = append(queue, imp)
			}
		}
	}

	packages := make([]string, 0, len(selected))
	for p := range selected {
		packages = append(packages, p)
	}
	sort.Strings(packages)
	if why := optionLike(rule.Name, "package", packages); why != "" {
		return "", nil, why
	}
	return strings.Join(packages, " "), expandAll(rule, map[string][]string{"{packages}": packages}), ""
}

// realPath resolves symlinks so that two spellings of one directory compare
// equal (macOS /var and /private/var, Windows short and long names).
func realPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}
