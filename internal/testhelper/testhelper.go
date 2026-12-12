// Package testhelper is shared test support. It is imported only by tests.
//
// Stand-in commands use the helper-process pattern: the test binary runs
// itself again with an environment switch and behaves like a tiny scripted
// command, so no test needs sh, bash, node, python or go to be runnable.
package testhelper

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jeremylongshore/code-intel/internal/gitx"
)

const envSwitch = "CODE_INTEL_TEST_HELPER"

// Main is called from TestMain. In a helper process it performs the scripted
// operations and exits; otherwise it runs the tests.
func Main(m *testing.M) {
	if os.Getenv(envSwitch) == "1" && len(os.Args) > 1 && os.Args[1] == "helper" {
		os.Exit(script(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// Cmd is the argv of a stand-in command. Operations, read left to right:
//
//	append FILE TEXT   add a line to FILE
//	put FILE TEXT      replace FILE's content with TEXT and a newline
//	waitsig FILE SECS  wait up to SECS seconds for SIGINT or SIGTERM; on one,
//	                   write its name to FILE and stop with exit code 130
//	args FILE ARGS...  add one line holding every remaining argument, then stop
//	cat FILE           copy FILE to stdout
//	gitenv FILE        add the name of every repository-binding variable it sees
//	exit N             stop with exit code N
func Cmd(ops ...string) []string {
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return append([]string{self, "helper"}, ops...)
}

func script(ops []string) int {
	for len(ops) > 0 {
		op := ops[0]
		ops = ops[1:]
		switch {
		case op == "append" && len(ops) >= 2:
			appendLine(ops[0], ops[1])
			ops = ops[2:]
		case op == "put" && len(ops) >= 2:
			if err := os.WriteFile(ops[0], []byte(ops[1]+"\n"), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 3
			}
			ops = ops[2:]
		case op == "args" && len(ops) >= 1:
			appendLine(ops[0], strings.Join(ops[1:], " "))
			return 0
		case op == "cat" && len(ops) >= 1:
			data, err := os.ReadFile(ops[0])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 3
			}
			os.Stdout.Write(data)
			ops = ops[1:]
		case op == "gitenv" && len(ops) >= 1:
			seen := ""
			for _, kv := range os.Environ() {
				if name, _, _ := strings.Cut(kv, "="); gitx.IsBindingVar(name) {
					seen += name + "\n"
				}
			}
			appendText(ops[0], seen)
			ops = ops[1:]
		case op == "waitsig" && len(ops) >= 2:
			secs, _ := strconv.Atoi(ops[1])
			sigs := make(chan os.Signal, 1)
			signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
			select {
			case sig := <-sigs:
				appendLine(ops[0], sig.String())
				return 130
			case <-time.After(time.Duration(secs) * time.Second):
			}
			ops = ops[2:]
		case op == "exit" && len(ops) >= 1:
			code, _ := strconv.Atoi(ops[0])
			return code
		default:
			fmt.Fprintf(os.Stderr, "testhelper: bad operation %q\n", op)
			return 2
		}
	}
	return 0
}

func appendLine(file, text string) { appendText(file, text+"\n") }

func appendText(file, text string) {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	defer f.Close()
	f.WriteString(text)
}

// Env is an environment for running the tool under test: the helper switch
// on, git bound to no repository and reading no user or system configuration.
func Env(t *testing.T, extra ...string) []string {
	t.Helper()
	empty := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	env := gitx.ScrubEnv(os.Environ())
	env = append(env, envSwitch+"=1", "GIT_CONFIG_GLOBAL="+empty, "GIT_CONFIG_NOSYSTEM=1")
	return append(env, extra...)
}

// TempDir is t.TempDir with symlinks resolved, so paths compare equal to the
// ones git reports.
func TempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// Write creates files (slash paths relative to dir) with their parents.
func Write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// JSON marshals v, for profiles whose commands hold platform paths.
func JSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// Git runs git in dir with a scrubbed, configuration-free environment.
func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH; this test needs it")
	}
	cmd := exec.Command("git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = Env(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// Repo creates a repository on branch main holding files in one commit.
func Repo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := TempDir(t)
	Write(t, dir, files)
	Git(t, dir, "init", "-q", "-b", "main")
	Git(t, dir, "add", "-A")
	Git(t, dir, "commit", "-q", "-m", "fixture")
	return dir
}

// Lines reads a file the helper wrote; a missing file is no lines.
func Lines(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}
