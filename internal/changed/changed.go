// Package changed is the `code-intel changed` command: list the changed
// files, select the tests, print the plan and (unless --print) run it.
package changed

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jeremylongshore/code-intel/internal/gitx"
	"github.com/jeremylongshore/code-intel/internal/profile"
	"github.com/jeremylongshore/code-intel/internal/runner"
	"github.com/jeremylongshore/code-intel/internal/selecting"
)

// Usage is printed by --help and after a bad argument.
const Usage = `usage: code-intel changed [--print] [--base REF] [--profile FILE] [--files PATH...]

Runs the tests the current change touches, and the full suite when unsure.

  --print         show the verdict, the reason and the commands; run nothing
  --base REF      measure changes from the merge base with REF
                  (default: the profile's "base", else origin/main;
                  the CODE_INTEL_BASE environment variable overrides the profile)
  --profile FILE  read this profile instead of .code-intel.json at the repository root
  --files PATH... select for these paths instead of asking git;
                  takes every remaining argument and implies --print

Relative FILE and PATH arguments are relative to the repository root, wherever
the command is started.
`

// Options is everything the command takes from its surroundings.
type Options struct {
	Args    []string
	Dir     string   // the directory the command was started in
	Env     []string // the process environment; scrubbed before any use
	Stdout  io.Writer
	Stderr  io.Writer
	Version string
	GoList  []string // replaces the go-packages selector command (tests)
}

type arguments struct {
	print    bool
	help     bool
	base     string
	profile  string
	files    []string
	explicit bool
}

func parseArgs(args []string) (arguments, error) {
	var a arguments
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(args[i], "=")
		next := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", name)
			}
			i++
			return args[i], nil
		}
		var err error
		switch name {
		case "--print":
			a.print = true
		case "-h", "--help":
			a.help = true
		case "--base":
			a.base, err = next()
		case "--profile":
			a.profile, err = next()
		case "--files":
			a.print, a.explicit = true, true
			a.files = append([]string{}, args[i+1:]...)
			if hasValue {
				a.files = append([]string{value}, a.files...)
			}
			return a, nil
		default:
			err = fmt.Errorf("unknown argument: %s", args[i])
		}
		if err != nil {
			return a, err
		}
	}
	return a, nil
}

// Run executes the command and returns its exit code: 0 when nothing needed
// running or everything passed, 2 for a usage, profile or repository error,
// otherwise the exit code of the first command that failed.
func Run(o Options) int {
	// Every line is made one line: file names, rule names and commands come
	// from the repository, and a name holding a newline must not be able to
	// print a line of its own (a fake "check-changed: verdict: none").
	say := func(format string, a ...any) {
		fmt.Fprintf(o.Stdout, "check-changed: %s\n", oneLine(fmt.Sprintf(format, a...)))
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(o.Stderr, "code-intel changed: %s\n", oneLine(fmt.Sprintf(format, a...)))
		return 2
	}

	args, err := parseArgs(o.Args)
	if err != nil {
		fail("%v", err)
		fmt.Fprint(o.Stderr, Usage)
		return 2
	}
	if args.help {
		fmt.Fprint(o.Stdout, Usage)
		return 0
	}

	// Everything is resolved from the repository root, so the command behaves
	// the same from any subdirectory.
	repo, err := gitx.Open(o.Dir, o.Env)
	if err != nil {
		return fail("not inside a git repository: %v", err)
	}
	profilePath := filepath.Join(repo.Root, profile.DefaultName)
	if args.profile != "" {
		profilePath = args.profile
		if !filepath.IsAbs(profilePath) {
			profilePath = filepath.Join(repo.Root, profilePath)
		}
	}
	prof, profileBytes, problems, err := profile.Load(profilePath)
	if errors.Is(err, os.ErrNotExist) {
		return fail("no profile at %s; run `code-intel init` to write one", profilePath)
	} else if err != nil {
		return fail("cannot read the profile: %v", err)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintf(o.Stderr, "code-intel changed: %s\n", oneLine(profilePath+": "+p.String()))
		}
		return fail("the profile is not valid; nothing was run")
	}

	baseRef := profile.DefaultBase
	if prof.Base != "" {
		baseRef = prof.Base
	}
	if v := lookupEnv(repo.Env(), "CODE_INTEL_BASE"); v != "" {
		baseRef = v
	}
	if args.base != "" {
		baseRef = args.base
	}

	// From here on an interrupt removes the private index and stops the
	// running command instead of leaving both behind.
	in := watchInterrupts()
	defer in.close()
	run := &runner.Runner{Dir: repo.Root, Env: repo.Env(), Stdout: o.Stdout, Stderr: o.Stderr, Supervisor: in,
		Notice: func(kind string, argv []string) { say("%s: %s", kind, runner.Quote(argv)) }}

	var files []string
	fullReason, mergeBase, tree, submodules := "", "", "", false
	if args.explicit {
		if files, err = explicitFiles(args.files); err != nil {
			return fail("%v", err)
		}
	} else if mergeBase, err = repo.MergeBase(baseRef); err != nil {
		mergeBase, fullReason = "", "cannot find a merge base with "+baseRef
	} else if snapshot, err := repo.Snapshot(); err != nil {
		fullReason = "git could not list the changed files: " + err.Error()
	} else {
		defer snapshot.Close()
		in.onCleanup(snapshot.Close)
		if args.print {
			files, err = snapshot.ChangedFiles(mergeBase) // writes nothing
		} else {
			// Stage first and take the changed files from the staged tree,
			// so the selection and the pass record's key are one state.
			var st gitx.Staged
			st, err = snapshot.Stage(mergeBase)
			files, tree, submodules = st.Files, st.Tree, st.Submodules
		}
		if err != nil {
			files, tree, fullReason = nil, "", "git could not list the changed files: "+err.Error()
		}
	}

	sel := selecting.Select(prof, files, fullReason, selecting.Options{Root: repo.Root, Exec: run, GoList: o.GoList})
	// A probe or go list stopped by an interrupt looks like a failure, which
	// would mean the full suite; it means stop.
	if code, ok := in.interrupted(); ok {
		say("interrupted")
		return code
	}
	say("verdict: %s", sel.Verdict)
	if sel.Reason != "" {
		say("reason: %s", sel.Reason)
	}
	for _, r := range sel.Rules {
		say("rule: %s: %s", r.Name, r.Selected)
	}
	for _, cmd := range sel.Commands() {
		say("run: %s", runner.Quote(cmd))
	}
	if args.print {
		return 0
	}

	record := func(verdict string, exit int, detail string) {
		line := fmt.Sprintf("%s\t%s\t%s\t%d\t%s\n", time.Now().UTC().Format(time.RFC3339), repo.Branch(), verdict, exit, oneLine(detail))
		if f, err := os.OpenFile(filepath.Join(repo.CommonDir, "check-changed.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
	}
	if sel.Verdict == selecting.None {
		record(selecting.None, 0, sel.Detail())
		return 0
	}

	// The pass record is keyed on the exact working state the commands will
	// see and on exactly what was decided about it. If any part of the key
	// is unknown, nothing is cached.
	passFile := ""
	switch {
	case tree == "" || mergeBase == "":
	case o.Version == "" || o.Version == "dev":
		say("note: no pass record is read or written: this is a development build (version %q), and two such builds cannot be told apart", o.Version)
	case submodules:
		say("note: no pass record is read or written: the repository has submodules, and the record's key cannot hold their working state")
	default:
		commands, _ := json.Marshal(sel.Commands())
		h := sha256.New()
		fmt.Fprintf(h, "code-intel pass record 2\ntree %s\nbase %s\nversion %s\nverdict %s\ncommands %s\nprofile %d\n",
			tree, mergeBase, o.Version, sel.Verdict, commands, len(profileBytes))
		h.Write(profileBytes)
		passFile = filepath.Join(repo.CommonDir, "code-intel", "passes", fmt.Sprintf("%x", h.Sum(nil)))
	}
	if passFile != "" {
		if when, err := os.ReadFile(passFile); err == nil {
			say("this exact tree already passed (%s); nothing to run", strings.TrimSpace(string(when)))
			record("cached", 0, sel.Verdict+": "+sel.Detail())
			return 0
		}
	}

	for _, cmd := range sel.Commands() {
		say("running: %s", runner.Quote(cmd))
		code, err := run.Run(cmd)
		if stop, ok := in.interrupted(); ok {
			say("interrupted (exit %d): %s", stop, runner.Quote(cmd))
			record("interrupted", stop, sel.Detail())
			return stop
		}
		if code != 0 {
			if code == 127 && err != nil {
				fail("%v", err)
			}
			say("FAILED (exit %d): %s", code, runner.Quote(cmd))
			record(sel.Verdict, code, sel.Detail())
			return code
		}
	}
	record(sel.Verdict, 0, sel.Detail())
	if passFile != "" {
		if err := os.MkdirAll(filepath.Dir(passFile), 0o755); err == nil {
			_ = os.WriteFile(passFile, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
		}
	}
	say("passed")
	return 0
}

// explicitFiles normalises --files arguments to repository-relative slash
// paths. They are relative to the repository root, wherever the command runs.
func explicitFiles(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, f := range in {
		clean := path.Clean(filepath.ToSlash(f))
		if f == "" || filepath.IsAbs(f) || path.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("--files takes paths relative to the repository root, not %q", f)
		}
		out = append(out, clean)
	}
	return out, nil
}

func lookupEnv(env []string, name string) string {
	value := ""
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			value = v
		}
	}
	return value
}

// oneLine replaces every control character (newline, carriage return, tab,
// escape and the rest) with a space, for the report and the log.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
