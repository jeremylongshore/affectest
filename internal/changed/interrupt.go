package changed

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
)

// interrupt handles SIGINT and SIGTERM for one run. The signal is passed on
// to the command that is running, if any, and the run unwinds normally once
// that command has exited, removing the private index on the way out. With
// nothing of ours running, the private index is removed and the process
// exits at once. A second signal kills the running command. Either way the
// exit code is 128 plus the signal number (130 for SIGINT).
type interrupt struct {
	mu      sync.Mutex
	caught  os.Signal
	child   *os.Process
	cleanup []func()
	exit    func(int)
	stop    chan struct{}
}

func watchInterrupts() *interrupt {
	in := &interrupt{exit: os.Exit, stop: make(chan struct{})}
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		defer signal.Stop(sigs)
		for {
			select {
			case sig := <-sigs:
				in.handle(sig)
			case <-in.stop:
				return
			}
		}
	}()
	return in
}

// close stops watching; signals are then handled by the Go runtime again.
func (in *interrupt) close() { close(in.stop) }

func (in *interrupt) onCleanup(f func()) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.cleanup = append(in.cleanup, f)
}

func (in *interrupt) handle(sig os.Signal) {
	in.mu.Lock()
	again := in.caught != nil
	in.caught = sig
	child, cleanup := in.child, in.cleanup
	in.mu.Unlock()
	if child != nil {
		if again {
			_ = child.Kill()
		} else {
			// On Windows this fails, but Ctrl-C has already reached every
			// process on the console, the command included.
			_ = child.Signal(sig)
		}
		return
	}
	for _, f := range cleanup {
		f()
	}
	in.exit(exitCodeFor(sig))
}

// Start is runner.Supervisor: after an interrupt nothing new starts.
func (in *interrupt) Start(cmd *exec.Cmd) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.caught != nil {
		return fmt.Errorf("not started: interrupted by %v", in.caught)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	in.child = cmd.Process
	return nil
}

// Exited is runner.Supervisor.
func (in *interrupt) Exited(*exec.Cmd) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.child = nil
}

// interrupted returns the exit code to stop with, once a signal has come.
func (in *interrupt) interrupted() (int, bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.caught == nil {
		return 0, false
	}
	return exitCodeFor(in.caught), true
}

func exitCodeFor(sig os.Signal) int {
	if n, ok := sig.(syscall.Signal); ok {
		return 128 + int(n)
	}
	return 130
}
