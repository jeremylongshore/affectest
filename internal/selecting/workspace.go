package selecting

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/glob"
	"github.com/jeremylongshore/code-intel/internal/profile"
)

type wsPackage struct {
	dir  string
	name string
	deps []string
}

// selectWorkspace: the changed packages plus everything that depends on them,
// worked out from the package.json files themselves.
func selectWorkspace(rule profile.Rule, files []string, o Options) (string, [][]string, string) {
	pkgs, why := readWorkspace(o.Root, rule.PackageRoots)
	if why != "" {
		return "", nil, why
	}
	byName := map[string]*wsPackage{}
	for i := range pkgs {
		byName[pkgs[i].name] = &pkgs[i]
	}

	selected := map[string]bool{} // by package directory
	var queue []*wsPackage
	for _, f := range files {
		var owner *wsPackage
		for i := range pkgs {
			if strings.HasPrefix(f, pkgs[i].dir+"/") && (owner == nil || len(pkgs[i].dir) > len(owner.dir)) {
				owner = &pkgs[i]
			}
		}
		if owner == nil {
			if dir := packageShapedDir(rule.PackageRoots, f); dir != "" {
				return "", nil, dir + " has no package.json (a package was added or removed)"
			}
			return "", nil, f + " is not inside any workspace package"
		}
		if !selected[owner.dir] {
			selected[owner.dir] = true
			queue = append(queue, owner)
		}
	}

	dependents := map[string][]*wsPackage{} // package name -> packages that depend on it
	for i := range pkgs {
		for _, dep := range pkgs[i].deps {
			if byName[dep] != nil {
				dependents[dep] = append(dependents[dep], &pkgs[i])
			}
		}
	}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, d := range dependents[p.name] {
			if !selected[d.dir] {
				selected[d.dir] = true
				queue = append(queue, d)
			}
		}
	}

	var dirs, slashed, names, filters []string
	for _, p := range pkgs { // already sorted by directory
		if selected[p.dir] {
			dirs = append(dirs, p.dir)
			slashed = append(slashed, p.dir+"/")
			names = append(names, p.name)
			filters = append(filters, "--filter", p.name)
		}
	}
	if usesPlaceholder(rule, "{names}") || usesPlaceholder(rule, "{filters}") {
		if why := optionLike(rule.Name, "package name", names); why != "" {
			return "", nil, why
		}
	}
	values := map[string][]string{"{dirs}": argPaths(slashed), "{names}": names, "{filters}": filters}
	return strings.Join(dirs, " "), expandAll(rule, values), ""
}

// readWorkspace reads every package manifest under the package roots. Any
// manifest that cannot be read, parsed or named makes the graph untrustworthy.
func readWorkspace(root string, roots []string) ([]wsPackage, string) {
	var pkgs []wsPackage
	names := map[string]string{}
	for _, dir := range PackageDirs(root, roots) {
		manifest := dir + "/package.json"
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(manifest)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Sprintf("cannot read %s", manifest)
		}
		var m struct {
			Name                 string                     `json:"name"`
			Dependencies         map[string]json.RawMessage `json:"dependencies"`
			DevDependencies      map[string]json.RawMessage `json:"devDependencies"`
			PeerDependencies     map[string]json.RawMessage `json:"peerDependencies"`
			OptionalDependencies map[string]json.RawMessage `json:"optionalDependencies"`
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, manifest + " is not valid JSON"
		}
		if m.Name == "" {
			return nil, manifest + " has no name"
		}
		if other, dup := names[m.Name]; dup {
			return nil, fmt.Sprintf("%s and %s are both named %s", other, dir, m.Name)
		}
		names[m.Name] = dir
		p := wsPackage{dir: dir, name: m.Name}
		for _, deps := range []map[string]json.RawMessage{m.Dependencies, m.DevDependencies, m.PeerDependencies, m.OptionalDependencies} {
			for dep := range deps {
				p.deps = append(p.deps, dep)
			}
		}
		pkgs = append(pkgs, p)
	}
	return pkgs, ""
}

// maxPackageDepth bounds how deep a package-root pattern is followed. Symlinked
// directories are never followed, so a loop cannot occur; the cap is a second
// guard. A package deeper than this is not found, so a change inside it is
// "not inside any workspace package": the full suite.
const maxPackageDepth = 64

// PackageDirs lists the directories that match the package-root patterns,
// sorted, as slash paths relative to root. node_modules and .git are skipped,
// and so is any directory reached through a symlink.
func PackageDirs(root string, patterns []string) []string {
	seen := map[string]bool{}
	for _, p := range patterns {
		expandDirs(root, "", strings.Split(p, "/"), seen)
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs
}

func expandDirs(root, rel string, segs []string, out map[string]bool) {
	if len(segs) == 0 {
		if rel != "" {
			out[rel] = true
		}
		return
	}
	if strings.Count(rel, "/")+1 > maxPackageDepth && rel != "" {
		return
	}
	seg := segs[0]
	if seg != "**" && !glob.HasWildcard(seg) {
		if next := path.Join(rel, seg); isDir(root, next) {
			expandDirs(root, next, segs[1:], out)
		}
		return
	}
	if seg == "**" {
		expandDirs(root, rel, segs[1:], out)
	}
	entries, _ := os.ReadDir(filepath.Join(root, filepath.FromSlash(rel)))
	for _, e := range entries {
		name := e.Name()
		next := path.Join(rel, name)
		// e.IsDir is false for a symlink, whatever it points at.
		if name == "node_modules" || name == ".git" || !e.IsDir() || strings.Count(next, "/")+1 > maxPackageDepth {
			continue
		}
		if seg == "**" {
			expandDirs(root, next, segs, out)
		} else if glob.MatchSegment(seg, name) {
			expandDirs(root, next, segs[1:], out)
		}
	}
}

// packageShapedDir returns the shortest directory prefix of file that matches
// a package-root pattern: where a package would be if it had a manifest.
func packageShapedDir(patterns []string, file string) string {
	segs := strings.Split(path.Dir(file), "/")
	for i := 1; i <= len(segs); i++ {
		if dir := strings.Join(segs[:i], "/"); dir != "." && glob.MatchAny(patterns, dir) {
			return dir
		}
	}
	return ""
}

// isDir reports whether rel is a directory itself, not a symlink to one.
func isDir(root, rel string) bool {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil && info.IsDir()
}
