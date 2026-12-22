package wiring

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jeremylongshore/affectest/internal/testhelper"
)

func TestMain(m *testing.M) { testhelper.Main(m) }

const zero = "0000000000000000000000000000000000000000"

// hookRepo is a scratch repository with three branches at three different
// commits. feature is checked out.
type hookRepo struct {
	dir, stub, log       string
	main, feature, other string
}

func newHookRepo(t *testing.T) *hookRepo {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hook is run by sh; on Windows that is the sh in Git for Windows, which this test does not locate")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not on PATH")
	}
	r := &hookRepo{dir: testhelper.Repo(t, map[string]string{"a.txt": "a\n"})}
	r.main = testhelper.Git(t, r.dir, "rev-parse", "HEAD")
	testhelper.Git(t, r.dir, "checkout", "-q", "-b", "other")
	testhelper.Write(t, r.dir, map[string]string{"o.txt": "o\n"})
	testhelper.Git(t, r.dir, "add", "-A")
	testhelper.Git(t, r.dir, "commit", "-q", "-m", "other")
	r.other = testhelper.Git(t, r.dir, "rev-parse", "HEAD")
	testhelper.Git(t, r.dir, "checkout", "-q", "-b", "feature", "main")
	testhelper.Write(t, r.dir, map[string]string{"f.txt": "f\n"})
	testhelper.Git(t, r.dir, "add", "-A")
	testhelper.Git(t, r.dir, "commit", "-q", "-m", "feature")
	r.feature = testhelper.Git(t, r.dir, "rev-parse", "HEAD")

	// A stand-in affectest that records its arguments and anything it
	// reads on stdin, and exits with $STUB_EXIT.
	r.stub = testhelper.TempDir(t)
	r.log = filepath.Join(r.stub, "log")
	script := "#!/bin/sh\necho \"args: $*\" >> \"$STUB_LOG\"\ncat >> \"$STUB_LOG\"\nexit \"${STUB_EXIT:-0}\"\n"
	if err := os.WriteFile(filepath.Join(r.stub, "affectest"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return r
}

// run executes hook (the whole file) as git would: sh, the remote name and
// URL as arguments, one line per pushed ref on stdin. withStub puts the
// stand-in affectest on PATH; PATH otherwise holds only what the hook needs.
func (r *hookRepo) run(t *testing.T, hook, stdin string, withStub bool, extraEnv ...string) (int, string, string) {
	t.Helper()
	return r.runWith(t, "sh", hook, stdin, withStub, extraEnv...)
}

func (r *hookRepo) runWith(t *testing.T, shell, hook, stdin string, withStub bool, extraEnv ...string) (int, string, string) {
	t.Helper()
	path := filepath.Join(r.dir, ".git", "hooks", "pre-push-under-test")
	if err := os.WriteFile(path, []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	var dirs []string
	if withStub {
		dirs = append(dirs, r.stub)
	}
	for _, tool := range []string{"git", "cat", shell} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not on PATH", tool)
		}
		dirs = append(dirs, filepath.Dir(p))
	}
	rest := filepath.Join(r.stub, "rest")
	_ = os.Remove(rest)
	cmd := exec.Command(shell, path, "origin", "https://example.invalid/repo.git")
	cmd.Dir = r.dir
	cmd.Env = append(testhelper.Env(t, extraEnv...), "PATH="+strings.Join(dirs, string(os.PathListSeparator)), "STUB_LOG="+r.log, "REST="+rest,
		// Keep the developer's shell start-up files out: zsh reads $ZDOTDIR/.zshenv
		// even when not interactive, and one that edits PATH can put a real
		// affectest ahead of the stub. ENV and BASH_ENV do the same for sh and bash.
		"ZDOTDIR="+t.TempDir(), "ENV=", "BASH_ENV=")
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	restData, _ := os.ReadFile(rest)
	return code, stderr.String(), string(restData)
}

func (r *hookRepo) checks(t *testing.T) []string {
	t.Helper()
	lines := testhelper.Lines(t, r.log)
	_ = os.Remove(r.log)
	return lines
}

func TestHookBlockExecutes(t *testing.T) {
	r := newHookRepo(t)
	// What the user's own hook does after the block: read the push lines.
	hook := "#!/bin/sh\n" + HookBlock + "cat > \"$REST\"\n"
	line := func(localRef, localSha, remoteRef, remoteSha string) string {
		return localRef + " " + localSha + " " + remoteRef + " " + remoteSha + "\n"
	}
	cases := []struct {
		name    string
		stdin   string
		code    int
		checked bool
		stderr  string
	}{
		{"the checked-out branch is checked", line("refs/heads/feature", r.feature, "refs/heads/feature", zero), 0, true, ""},
		{"HEAD pushed under another name is checked", line("HEAD", r.feature, "refs/heads/copy", zero), 0, true, ""},
		{"a branch that is not checked out blocks the push", line("refs/heads/other", r.other, "refs/heads/other", zero), 1, false, "other is not the checked-out commit"},
		{"main pushed to another branch name is not skipped", line("refs/heads/main", r.main, "refs/heads/copy", zero), 1, false, "main is not the checked-out commit"},
		{"one unchecked branch among several blocks the push", line("refs/heads/feature", r.feature, "refs/heads/feature", zero) + line("refs/heads/other", r.other, "refs/heads/other", zero), 1, false, "other is not the checked-out commit"},
		{"a push to the default branch is skipped", line("refs/heads/other", r.other, "refs/heads/main", r.main), 0, false, ""},
		{"a push to master is skipped", line("refs/heads/other", r.other, "refs/heads/master", zero), 0, false, ""},
		{"a tag is skipped", line("refs/tags/v1", r.other, "refs/tags/v1", zero), 0, false, ""},
		{"a deletion is skipped", line("(delete)", zero, "refs/heads/old", r.other), 0, false, ""},
		{"nothing pushed", "", 0, false, ""},
	}
	// Every shell init accepts in a shebang must run the block the same way.
	var shells []string
	for _, sh := range []string{"sh", "bash", "dash", "zsh", "ksh"} {
		if _, err := exec.LookPath(sh); err == nil {
			shells = append(shells, sh)
		}
	}
	for _, c := range cases {
		for _, shell := range shells {
			t.Run(shell+"/"+c.name, func(t *testing.T) {
				code, stderr, rest := r.runWith(t, shell, hook, c.stdin, true)
				checks := r.checks(t)
				if code != c.code || !strings.Contains(stderr, c.stderr) {
					t.Fatalf("exit %d, want %d; stderr:\n%s", code, c.code, stderr)
				}
				if c.checked != (len(checks) > 0) {
					t.Fatalf("check ran: %v, want %v (%q)", len(checks) > 0, c.checked, checks)
				}
				if c.checked && (len(checks) != 1 || checks[0] != "args: changed") {
					t.Errorf("the check must run as `affectest changed` with nothing on stdin, got %q", checks)
				}
				if code == 0 && rest != c.stdin {
					t.Errorf("the rest of the hook must read the push lines unchanged:\ngot  %q\nwant %q", rest, c.stdin)
				}
			})
		}
	}
	t.Logf("shells exercised: %v", shells)

	t.Run("a failing check stops the push with its exit code", func(t *testing.T) {
		code, _, rest := r.run(t, hook, line("refs/heads/feature", r.feature, "refs/heads/feature", zero), true, "STUB_EXIT=3")
		if code != 3 || rest != "" || len(r.checks(t)) != 1 {
			t.Errorf("exit %d, rest %q", code, rest)
		}
	})
	t.Run("a missing affectest stops the push", func(t *testing.T) {
		code, stderr, _ := r.run(t, hook, line("refs/heads/feature", r.feature, "refs/heads/feature", zero), false)
		if code != 1 || !strings.Contains(stderr, "affectest is not installed") {
			t.Errorf("exit %d\n%s", code, stderr)
		}
	})
}

func TestPlacedHookKeepsStdinForTheRest(t *testing.T) {
	r := newHookRepo(t)
	// A user's hook that reads the push lines itself, as git-lfs does.
	own := "#!/bin/sh\n# my hook\nwhile read -r a b c d; do echo \"$a $c\" >> \"$REST\"; done\n"
	hook, err := PlaceHook(own)
	if err != nil {
		t.Fatal(err)
	}
	stdin := "refs/heads/feature " + r.feature + " refs/heads/feature " + zero + "\n" +
		"refs/heads/feature " + r.feature + " refs/heads/copy " + zero + "\n"
	code, stderr, rest := r.run(t, hook, stdin, true)
	if code != 0 || len(r.checks(t)) != 1 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	if want := "refs/heads/feature refs/heads/feature\nrefs/heads/feature refs/heads/copy\n"; rest != want {
		t.Errorf("the user's own loop read %q, want %q", rest, want)
	}
}
