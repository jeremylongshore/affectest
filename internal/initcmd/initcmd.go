// Package initcmd is `code-intel init`: detect the stack, write a starter
// profile and wire the check into the repository.
package initcmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jeremylongshore/code-intel/internal/gitx"
	"github.com/jeremylongshore/code-intel/internal/profile"
	"github.com/jeremylongshore/code-intel/internal/wiring"
)

// Usage is printed by --help and after a bad argument.
const Usage = `usage: code-intel init [--dry-run] [--force]

Detects the stack at the repository root, writes a starter .code-intel.json
and wires "code-intel changed" into package.json, the pre-push hook and
CLAUDE.md / AGENTS.md. Every file written is printed. Nothing is committed.

  --dry-run  print what would be written; write nothing
  --force    overwrite an existing .code-intel.json
`

// Options is everything the command takes from its surroundings.
type Options struct {
	Args   []string
	Dir    string
	Env    []string
	Stdout io.Writer
	Stderr io.Writer
}

type state struct {
	root   string
	dryRun bool
	out    io.Writer
	failed bool
}

// Run executes the command: 0 on success, 1 when something could not be
// written or detected, 2 for a usage error.
func Run(o Options) int {
	s := &state{out: o.Stdout}
	force := false
	for _, a := range o.Args {
		switch a {
		case "--dry-run":
			s.dryRun = true
		case "--force":
			force = true
		case "-h", "--help":
			fmt.Fprint(o.Stdout, Usage)
			return 0
		default:
			fmt.Fprintf(o.Stderr, "code-intel init: unknown argument: %s\n%s", a, Usage)
			return 2
		}
	}

	// Work from the repository root wherever the command was started. Outside
	// a repository the profile can still be written; the hook cannot.
	repo, repoErr := gitx.Open(o.Dir, o.Env)
	s.root = o.Dir
	if repoErr == nil {
		s.root = repo.Root
	}

	profilePath := filepath.Join(s.root, profile.DefaultName)
	if _, err := os.Stat(profilePath); err == nil && !force {
		s.say("kept %s (it exists; --force overwrites it)", profile.DefaultName)
	} else {
		prof, notes, err := detect(s.root)
		for _, n := range notes {
			s.say("note: %s", n)
		}
		if err != nil {
			fmt.Fprintf(o.Stderr, "code-intel init: %v\n", err)
			return 1
		}
		data := prof.Marshal()
		if _, problems := profile.Parse(data); len(problems) > 0 {
			fmt.Fprintf(o.Stderr, "code-intel init: the generated profile is not valid (%s); this is a bug\n", problems[0])
			return 1
		}
		s.write(profile.DefaultName, data, 0o644)
		s.say("note: read %s before relying on it; it is a starting point, and anything it does not cover runs the full suite", profile.DefaultName)
	}

	s.packageScript()
	if repoErr != nil {
		s.say("note: not a git repository, so no pre-push hook was wired")
	} else {
		s.prePush(repo)
	}
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		if data, err := os.ReadFile(filepath.Join(s.root, name)); err == nil {
			if !wiring.DocsMarkersOK(string(data)) {
				s.failed = true
				s.say("note: %s was not edited: its %s and %s lines do not pair up, so replacing the block could delete your text. Fix the markers or add the block yourself:", name, wiring.DocsBegin, wiring.DocsEnd)
				s.say("%s", strings.TrimRight(wiring.DocsBlock, "\n"))
				continue
			}
			s.update(name, data, []byte(wiring.UpsertDocs(string(data))), 0o644, "the Essential commands block")
		}
	}
	if s.failed {
		return 1
	}
	return 0
}

func (s *state) say(format string, a ...any) { fmt.Fprintf(s.out, format+"\n", a...) }

// write creates or replaces a file under the root and says so.
func (s *state) write(name string, data []byte, mode os.FileMode) {
	if s.dryRun {
		s.say("would write %s", name)
		return
	}
	path := filepath.Join(s.root, filepath.FromSlash(name))
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = os.WriteFile(path, data, mode)
	}
	if err == nil && mode&0o111 != 0 {
		err = os.Chmod(path, mode) // WriteFile keeps the mode of a file that already existed
	}
	if err != nil {
		s.failed = true
		s.say("FAILED to write %s: %v", name, err)
		return
	}
	s.say("wrote %s", name)
}

// update writes a file only when its content changes.
func (s *state) update(name string, old, updated []byte, mode os.FileMode, what string) {
	if bytes.Equal(old, updated) {
		s.say("kept %s (%s is already there)", name, what)
		return
	}
	s.write(name, updated, mode)
}

const scriptName, scriptCommand = "check:changed", "code-intel changed"

// packageScript adds the check:changed script to package.json by inserting
// text, so key order, indentation and everything else stay as they were.
func (s *state) packageScript() {
	data, err := os.ReadFile(filepath.Join(s.root, "package.json"))
	if err != nil {
		return
	}
	var m struct {
		Scripts map[string]json.RawMessage `json:"scripts"`
	}
	if json.Unmarshal(data, &m) != nil {
		return // detect already reported an unreadable package.json
	}
	if _, ok := m.Scripts[scriptName]; ok {
		s.say("kept package.json (it already has a %s script)", scriptName)
		return
	}
	updated, err := addScript(data)
	if err != nil {
		s.say(`note: could not edit package.json safely (%v); add this to its "scripts" yourself: "%s": "%s"`, err, scriptName, scriptCommand)
		return
	}
	s.write("package.json", updated, 0o644)
	s.say(`note: package.json gained one line, "%s": "%s"; the rest of the file is unchanged`, scriptName, scriptCommand)
}

// addScript inserts the script as the first entry of "scripts" (creating the
// object if needed) and proves the result is the same document plus that entry.
func addScript(data []byte) ([]byte, error) {
	entry := fmt.Sprintf("%q: %q", scriptName, scriptCommand)
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("it is not a JSON object")
	}
	rootOpen := int(dec.InputOffset())
	rootEmpty := !dec.More()
	insertAt, text := -1, ""
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if key != "scripts" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
			return nil, errors.New(`"scripts" is not an object`)
		}
		insertAt = int(dec.InputOffset())
		indent := leadingSpace(data[insertAt:])
		switch {
		case !dec.More():
			text = "\n    " + entry + "\n  "
		case strings.Contains(indent, "\n"):
			text = indent + entry + ","
		default:
			text = entry + ", "
		}
		break
	}
	if insertAt < 0 {
		insertAt = rootOpen
		text = "\n  \"scripts\": {\n    " + entry + "\n  }"
		if rootEmpty {
			text += "\n"
		} else {
			text += ","
			if !strings.Contains(leadingSpace(data[insertAt:]), "\n") {
				text += " "
			}
		}
	}
	updated := append(append(append([]byte{}, data[:insertAt]...), text...), data[insertAt:]...)

	var before, after map[string]any
	if err := json.Unmarshal(data, &before); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(updated, &after); err != nil {
		return nil, errors.New("the edit would not be valid JSON")
	}
	scripts, _ := before["scripts"].(map[string]any)
	if scripts == nil {
		scripts = map[string]any{}
	}
	scripts[scriptName] = scriptCommand
	before["scripts"] = scripts
	want, _ := json.Marshal(before)
	got, _ := json.Marshal(after)
	if !bytes.Equal(want, got) {
		return nil, errors.New("the edit would change more than the scripts entry")
	}
	return updated, nil
}

func leadingSpace(b []byte) string {
	n := 0
	for n < len(b) && (b[n] == ' ' || b[n] == '\t' || b[n] == '\n' || b[n] == '\r') {
		n++
	}
	return string(b[:n])
}

// prePush wires the hook: husky if the repository uses it, a printed snippet
// for lefthook, otherwise .githooks/pre-push. It never changes git config.
func (s *state) prePush(repo *gitx.Repo) {
	switch {
	case exists(s.root, ".husky"):
		old, _ := os.ReadFile(filepath.Join(s.root, ".husky", "pre-push"))
		s.placeHook(".husky/pre-push", old, string(old))
	case exists(s.root, "lefthook.yml"):
		s.say("note: lefthook.yml is not edited. Add this to it yourself:")
		s.say("%s", "  pre-push:\n    commands:\n      code-intel:\n        run: code-intel changed")
	default:
		hooks, err := repo.HooksDir()
		ours := filepath.Join(repo.Root, ".githooks")
		standard := filepath.Join(repo.CommonDir, "hooks")
		if err != nil || (!samePath(hooks, ours) && !samePath(hooks, standard)) {
			s.say("note: core.hooksPath already points at %s, so no hook was written. Add this to its pre-push hook:", hooks)
			s.say("%s", strings.TrimRight(wiring.HookBlock, "\n"))
			return
		}
		old, _ := os.ReadFile(filepath.Join(ours, "pre-push"))
		content := string(old)
		if content == "" {
			content = "#!/bin/sh\n"
		}
		if !s.placeHook(".githooks/pre-push", old, content) {
			return
		}
		if !samePath(hooks, ours) {
			s.say("note: git does not read .githooks until you run this (init does not change your git config):")
			s.say("  git config core.hooksPath .githooks")
		}
	}
}

// placeHook puts the block at the top of a hook, or, when the hook cannot be
// edited safely, leaves it untouched and prints the block to paste by hand.
// It reports whether the block is in place.
func (s *state) placeHook(name string, old []byte, content string) bool {
	updated, err := wiring.PlaceHook(content)
	if err != nil {
		s.failed = true
		s.say("note: %s was not edited: %v. Add this block yourself, as the first command of a POSIX shell pre-push hook:", name, err)
		s.say("%s", strings.TrimRight(wiring.HookBlock, "\n"))
		return false
	}
	s.update(name, old, []byte(updated), 0o755, "the code-intel block")
	return true
}

func samePath(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || (runtime.GOOS == "windows" && strings.EqualFold(a, b))
}
