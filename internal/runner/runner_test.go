package runner_test

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jeremylongshore/code-intel/internal/runner"
	"github.com/jeremylongshore/code-intel/internal/testhelper"
)

func TestMain(m *testing.M) { testhelper.Main(m) }

func TestQuote(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"pnpm", "-s", "build"}, "pnpm -s build"},
		{[]string{"go", "test", "./..."}, "go test ./..."},
		{[]string{"pnpm", "--filter", "@x/api", "test:unit"}, "pnpm --filter @x/api test:unit"},
		{[]string{"python", "-c", "import testmon"}, "python -c 'import testmon'"},
		{[]string{"echo", ""}, "echo ''"},
		{[]string{"echo", "it's"}, `echo 'it'\''s'`},
		{[]string{"sh", "$(rm -rf x)", "a;b", "*"}, "sh '$(rm -rf x)' 'a;b' '*'"},
	}
	for _, c := range cases {
		if got := runner.Quote(c.argv); got != c.want {
			t.Errorf("Quote(%q) = %s, want %s", c.argv, got, c.want)
		}
	}
}

func TestRun(t *testing.T) {
	dir := testhelper.TempDir(t)
	log := filepath.Join(dir, "log")
	var stdout bytes.Buffer
	var notices []string
	r := &runner.Runner{Dir: dir, Env: testhelper.Env(t), Stdout: &stdout, Stderr: &stdout,
		Notice: func(kind string, argv []string) { notices = append(notices, kind+" "+argv[len(argv)-1]) }}

	testhelper.Write(t, dir, map[string]string{"data.txt": "streamed\n"})
	if code, err := r.Run(testhelper.Cmd("append", log, "ran", "cat", "data.txt")); code != 0 || err != nil {
		t.Errorf("exit %d, %v", code, err)
	}
	if stdout.String() != "streamed\n" {
		t.Errorf("output is streamed from the working directory, got %q", stdout.String())
	}
	if code, _ := r.Run(testhelper.Cmd("exit", "42")); code != 42 {
		t.Errorf("exit %d, want 42", code)
	}
	if code, err := r.Run([]string{"code-intel-no-such-command"}); code != 127 || err == nil {
		t.Errorf("a command that cannot start: exit %d, %v", code, err)
	}

	// An argument is passed as one argument, whatever characters it holds.
	odd := "a b; $(touch " + filepath.Join(dir, "injected") + ") && 'x' \"y\" *"
	if code, _ := r.Run(testhelper.Cmd("args", log, odd)); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got := testhelper.Lines(t, log); !reflect.DeepEqual(got, []string{"ran", odd}) {
		t.Errorf("logged %q", got)
	}
	if testhelper.Lines(t, filepath.Join(dir, "injected")) != nil {
		t.Error("an argument was interpreted by a shell")
	}

	if err := r.Probe(testhelper.Cmd("exit", "0")); err != nil {
		t.Errorf("probe: %v", err)
	}
	if err := r.Probe(testhelper.Cmd("exit", "1")); err == nil {
		t.Error("a failing probe must return an error")
	}
	if err := r.Probe([]string{"code-intel-no-such-command"}); err == nil {
		t.Error("a missing probe command must return an error")
	}
	out, err := r.Output(testhelper.Cmd("cat", "data.txt"))
	if err != nil || string(out) != "streamed\n" {
		t.Errorf("output %q, %v", out, err)
	}
	if _, err := r.Output(testhelper.Cmd("cat", "missing.txt")); err == nil || !strings.Contains(err.Error(), "missing.txt") {
		t.Errorf("a failing selector must return its first stderr line, got %v", err)
	}
	if want := []string{"probe 0", "probe 1", "probe code-intel-no-such-command", "select data.txt", "select missing.txt"}; !reflect.DeepEqual(notices, want) {
		t.Errorf("notices %v, want %v", notices, want)
	}
}
