// Package runner starts child commands: argv arrays only, never a shell.
package runner

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"strings"
)

// Runner starts commands in one directory with one environment.
type Runner struct {
	Dir    string
	Env    []string // must already be scrubbed (gitx.ScrubEnv)
	Stdout io.Writer
	Stderr io.Writer
	// Notice, when set, is told about every probe and selector command
	// before it starts, so nothing runs unannounced.
	Notice func(kind string, argv []string)
	// Supervisor, when set, starts every command in place of cmd.Start and
	// is told when it has exited, so an interrupt can be passed on to it.
	Supervisor Supervisor
}

// Supervisor starts commands and tracks the one that is running.
type Supervisor interface {
	Start(cmd *exec.Cmd) error
	Exited(cmd *exec.Cmd)
}

// exec runs cmd to completion, through the supervisor when there is one.
func (r *Runner) exec(cmd *exec.Cmd) error {
	if r.Supervisor == nil {
		return cmd.Run()
	}
	if err := r.Supervisor.Start(cmd); err != nil {
		return err
	}
	defer r.Supervisor.Exited(cmd)
	return cmd.Wait()
}

func (r *Runner) command(argv []string, extraEnv ...string) *exec.Cmd {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = r.Dir
	cmd.Env = append(append([]string{}, r.Env...), extraEnv...)
	return cmd
}

func (r *Runner) notice(kind string, argv []string) {
	if r.Notice != nil {
		r.Notice(kind, argv)
	}
}

// Run streams the command's output and returns its exit code: 0 on success,
// 127 when it could not be started.
func (r *Runner) Run(argv []string) (int, error) {
	cmd := r.command(argv)
	cmd.Stdout, cmd.Stderr = r.Stdout, r.Stderr
	err := r.exec(cmd)
	return exitCode(err), err
}

// Probe runs a command for its exit status only.
func (r *Runner) Probe(argv []string) error {
	r.notice("probe", argv)
	return r.exec(r.command(argv))
}

// Output runs a selector command and returns its stdout.
func (r *Runner) Output(argv []string, extraEnv ...string) ([]byte, error) {
	r.notice("select", argv)
	cmd := r.command(argv, extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := r.exec(cmd)
	out := stdout.Bytes()
	if err != nil {
		if line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); line != "" {
			return nil, errors.New(strings.TrimSpace(line))
		}
		return nil, err
	}
	return out, nil
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code > 0 {
			return code
		}
		return 1 // killed by a signal
	}
	return 127
}

const safeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-"

// Quote joins argv for display, quoting as a POSIX shell would need. The
// result is only ever printed; commands are never run through a shell.
func Quote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a != "" && strings.Trim(a, safeChars) == "" {
			parts[i] = a
		} else {
			parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(parts, " ")
}
