// Package gitx runs the few git commands the tool needs, always with the
// repository-binding environment removed.
package gitx

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// BindingVars are the variables git exports to hooks that tie every child git
// command to one repository (the list `git rev-parse --local-env-vars` prints).
// A test suite started from a pre-push hook that inherits them runs its fixture
// `git init` and `git commit` against the real repository.
var BindingVars = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
	"GIT_IMPLICIT_WORK_TREE", "GIT_GRAFT_FILE", "GIT_NO_REPLACE_OBJECTS",
	"GIT_REPLACE_REF_BASE", "GIT_SHALLOW_FILE",
}

// IsBindingVar reports whether name is one of BindingVars. Windows environment
// names are case-insensitive.
func IsBindingVar(name string) bool {
	for _, v := range BindingVars {
		if name == v || (runtime.GOOS == "windows" && strings.EqualFold(name, v)) {
			return true
		}
	}
	return false
}

// ScrubEnv returns env ("NAME=value" entries) without the binding variables.
func ScrubEnv(env []string) []string { return scrub(env, IsBindingVar) }

func scrub(env []string, drop func(name string) bool) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); !drop(name) {
			out = append(out, kv)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Repo is a git work tree, found from any directory inside it.
type Repo struct {
	Root      string // absolute path of the work tree's top level
	CommonDir string // absolute path of the shared git directory
	env       []string
}

// Open finds the repository containing dir. env is scrubbed before any use.
func Open(dir string, env []string) (*Repo, error) {
	r := &Repo{env: ScrubEnv(env)}
	// Ask the installed git too, in case a newer version binds a repository
	// through a variable this list does not know yet.
	if more, err := r.run(dir, nil, "rev-parse", "--local-env-vars"); err == nil {
		r.env = scrub(r.env, func(name string) bool { return contains(strings.Fields(more), name) })
	}
	top, err := r.run(dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	r.Root = filepath.FromSlash(strings.TrimRight(top, "\r\n"))
	common, err := r.line("rev-parse", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	r.CommonDir = r.abs(common)
	return r, nil
}

// Env is the scrubbed environment every child command must be started with.
func (r *Repo) Env() []string { return r.env }

func (r *Repo) abs(p string) string {
	p = filepath.FromSlash(p)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(r.Root, p)
}

// run executes git and returns its stdout. On failure the error carries the
// first line git wrote to stderr.
func (r *Repo) run(dir string, extraEnv []string, args ...string) (string, error) {
	out, _, err := r.exec(dir, extraEnv, args...)
	return out, err
}

// strict is run for the commands that list or stage the working state: any
// output on stderr is a failure too, even with exit status 0. git reports an
// unreadable directory ("warning: could not open directory 'x/': Permission
// denied") or an embedded repository that way and carries on, and a listing
// that skipped part of the tree must not be read as "nothing changed there".
func (r *Repo) strict(dir string, extraEnv []string, args ...string) (string, error) {
	out, stderr, err := r.exec(dir, extraEnv, args...)
	if err == nil && strings.TrimSpace(stderr) != "" {
		err = errors.New(firstLine(stderr))
	}
	return out, err
}

func (r *Repo) exec(dir string, extraEnv []string, args ...string) (string, string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	// Never let one of our read-only calls rewrite the index as a side effect.
	cmd.Env = append(append(append([]string{}, r.env...), "GIT_OPTIONAL_LOCKS=0"), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := firstLine(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", stderr.String(), errors.New(msg)
	}
	return stdout.String(), stderr.String(), nil
}

func (r *Repo) line(args ...string) (string, error) {
	out, err := r.run(r.Root, nil, args...)
	return strings.TrimRight(out, "\r\n"), err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// MergeBase returns the commit changes are measured from.
func (r *Repo) MergeBase(ref string) (string, error) {
	if strings.HasPrefix(ref, "-") {
		return "", fmt.Errorf("%q is not a git ref", ref)
	}
	return r.line("merge-base", ref, "HEAD")
}

// Branch is the current branch name, or "detached".
func (r *Repo) Branch() string {
	b, err := r.line("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || b == "" || b == "HEAD" {
		return "detached"
	}
	return b
}

// HooksDir is the directory git reads hooks from, honouring core.hooksPath.
func (r *Repo) HooksDir() (string, error) {
	p, err := r.line("rev-parse", "--git-path", "hooks")
	if err != nil {
		return "", err
	}
	return r.abs(p), nil
}

// Snapshot is a private copy of the index. Everything that reads or stages
// the working tree goes through it, so the real index is never written.
type Snapshot struct {
	repo  *Repo
	dir   string
	index string
}

// Snapshot copies the index to a temporary file outside the repository.
func (r *Repo) Snapshot() (*Snapshot, error) {
	real, err := r.line("rev-parse", "--git-path", "index")
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "code-intel-index-")
	if err != nil {
		return nil, err
	}
	s := &Snapshot{repo: r, dir: dir, index: filepath.Join(dir, "index")}
	// git trusts an entry's cached stat data only when the entry is older
	// than the index file; an entry as new as the index is "racily clean" and
	// its content is compared. A copy with a fresh mtime would make every
	// such entry look safely old, hiding a same-size edit made in the same
	// second as the last index write. So the copy keeps the real index's
	// mtime. The stat comes before the read: if the index is rewritten in
	// between, the copy looks older than its content, which only makes git
	// compare more files.
	info, err := os.Stat(r.abs(real))
	var data []byte
	if err == nil {
		data, err = os.ReadFile(r.abs(real))
	}
	if errors.Is(err, os.ErrNotExist) {
		return s, nil // a repository with nothing staged yet has no index file
	}
	if err == nil {
		err = os.WriteFile(s.index, data, 0o600)
	}
	if err == nil {
		err = os.Chtimes(s.index, info.ModTime(), info.ModTime())
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close removes the temporary index.
func (s *Snapshot) Close() { _ = os.RemoveAll(s.dir) }

// git runs a listing or staging command against the private index. Any
// stderr output fails it (see strict). core.safecrlf=false only silences
// the line-ending conversion notice ("LF will be replaced by CRLF"), which is
// not a problem with the listing; conversion itself is unchanged.
func (s *Snapshot) git(args ...string) (string, error) {
	return s.repo.strict(s.repo.Root, []string{"GIT_INDEX_FILE=" + s.index}, append([]string{"-c", "core.safecrlf=false"}, args...)...)
}

// ChangedFiles lists, without writing anything, every path that differs
// between base and the working tree (committed, staged and unstaged) plus
// untracked files that are not ignored. It serves --print; a real run uses
// Stage. Renames are listed as a delete and an add, so the old path is
// judged by the rules too. Any git failure is returned, never swallowed: an
// empty list only means "nothing changed" when both commands succeeded.
func (s *Snapshot) ChangedFiles(base string) ([]string, error) {
	// --ignore-submodules=none: diff.ignoreSubmodules and a .gitmodules
	// "ignore = all" would otherwise hide a moved or dirty submodule.
	diff, err := s.git("diff", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=none", "-z", base, "--")
	if err != nil {
		return nil, err
	}
	untracked, err := s.git("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return splitUnique(diff + untracked), nil
}

// Staged is the working state staged into the private index.
type Staged struct {
	Tree       string   // tree id of the whole working state
	Files      []string // paths that differ between base and Tree
	Submodules bool     // Tree holds at least one submodule (gitlink)
}

// Stage stages the whole working state (tracked, staged and untracked files
// that are not ignored) into the private index, writes its tree, and lists
// the paths that differ between base and that tree. The list and the tree
// describe one state, so a pass record keyed on Tree is about exactly what
// was selected; an edit made while the tool runs is in neither.
//
// A tree records only the commit a submodule points at. When there are
// submodules, the paths whose work tree differs from the staged state are
// added too, so a dirty submodule is selected; such a tree must not key a
// pass record (see Submodules).
//
// It writes objects to the object store, never the real index.
func (s *Snapshot) Stage(base string) (Staged, error) {
	var st Staged
	if _, err := s.git("add", "-A"); err != nil {
		return st, err
	}
	out, err := s.git("write-tree")
	if err != nil {
		return st, err
	}
	st.Tree = strings.TrimSpace(out)
	diff, err := s.git("diff", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=none", "-z", base, st.Tree, "--")
	if err != nil {
		return st, err
	}
	stage, err := s.git("ls-files", "--stage", "-z")
	if err != nil {
		return st, err
	}
	for _, entry := range strings.Split(stage, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			st.Submodules = true
			break
		}
	}
	dirty := ""
	if st.Submodules {
		if dirty, err = s.git("diff", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=none", "-z", "--"); err != nil {
			return st, err
		}
	}
	st.Files = splitUnique(diff + dirty)
	return st, nil
}

func splitUnique(nulSeparated string) []string {
	seen := map[string]bool{}
	var files []string
	for _, f := range strings.Split(nulSeparated, "\x00") {
		if f != "" && !seen[f] {
			seen[f] = true
			files = append(files, f)
		}
	}
	sort.Strings(files)
	return files
}
