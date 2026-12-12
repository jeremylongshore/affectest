package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jeremylongshore/code-intel/internal/testhelper"
)

// TestMain lets the test binary stand in for the code-intel binary:
// with CODE_INTEL_AS_MAIN=1 it runs main with its arguments. A stand-in
// command it starts (the helper) inherits that variable, so the helper check
// comes first.
func TestMain(m *testing.M) {
	if os.Getenv("CODE_INTEL_AS_MAIN") == "1" && (len(os.Args) < 2 || os.Args[1] != "helper") {
		main()
	}
	testhelper.Main(m)
}

func TestCommands(t *testing.T) {
	cases := []struct {
		args []string
		code int
		want string
	}{
		{[]string{"version"}, 0, "dev\n"},
		{[]string{"--version"}, 0, "dev\n"},
		{[]string{"help"}, 0, "usage: code-intel <command>"},
		{[]string{"changed", "--help"}, 0, "usage: code-intel changed"},
		{[]string{"init", "--help"}, 0, "usage: code-intel init"},
		{[]string{"doctor", "--help"}, 0, "usage: code-intel doctor"},
		{nil, 2, "usage: code-intel <command>"},
		{[]string{"bogus"}, 2, `unknown command "bogus"`},
		{[]string{"changed", "--bogus"}, 2, "unknown argument: --bogus"},
	}
	for _, c := range cases {
		var out bytes.Buffer
		if code := run(c.args, &out, &out); code != c.code || !strings.Contains(out.String(), c.want) {
			t.Errorf("code-intel %v: exit %d, want %d and %q\n%s", c.args, code, c.code, c.want, out.String())
		}
	}
}

func TestInterruptCleansUpAndStopsTheChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot send SIGINT to a single process; Ctrl-C reaches every process on the console instead")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := testhelper.TempDir(t) // TMPDIR of the tool, where its private index lives
	marks := testhelper.TempDir(t)
	started, got := filepath.Join(marks, "started"), filepath.Join(marks, "got")
	dir := testhelper.Repo(t, map[string]string{
		".code-intel.json": testhelper.JSON(t, map[string]any{
			"version": 1,
			"full":    map[string]any{"run": [][]string{testhelper.Cmd("append", started, "yes", "waitsig", got, "20")}},
			"rules":   []any{},
		}),
		"notes.txt": "x\n",
	})
	testhelper.Write(t, dir, map[string]string{"notes.txt": "changed\n"}) // no rule: the full suite

	cmd := exec.Command(self, "changed", "--base", "HEAD")
	cmd.Dir = dir
	cmd.Env = testhelper.Env(t, "CODE_INTEL_AS_MAIN=1", "TMPDIR="+tmp)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := os.Stat(started); return err == nil }, "the profile's command to start") // out is still being written: not read here
	if leftovers(t, tmp) != 1 {
		t.Fatalf("expected the private index in %s while the command runs", tmp)
	}

	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("code-intel did not exit after SIGINT\n%s", out.String())
	}
	if code := cmd.ProcessState.ExitCode(); code != 130 {
		t.Errorf("exit code %d, want 130 (interrupted)\n%s", code, out.String())
	}
	if n := leftovers(t, tmp); n != 0 {
		t.Errorf("%d private index director(ies) left in %s", n, tmp)
	}
	waitFor(t, func() bool { return len(testhelper.Lines(t, got)) > 0 }, "the running command to receive the signal")
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func leftovers(t *testing.T, tmp string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(tmp, "code-intel-index-*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}
