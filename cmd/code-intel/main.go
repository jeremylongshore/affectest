// Command code-intel runs the tests a change touches before a push, and the
// full suite whenever it cannot tell.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/jeremylongshore/code-intel/internal/changed"
	"github.com/jeremylongshore/code-intel/internal/doctor"
	"github.com/jeremylongshore/code-intel/internal/initcmd"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const usage = `usage: code-intel <command> [arguments]

  changed   run the tests the current change touches (--print to only show them)
  init      write a starter profile and the pre-push wiring for this repository
  doctor    check the profile, the rules and the wiring
  version   print the version

Run "code-intel <command> --help" for a command's arguments.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "code-intel: %v\n", err)
		return 2
	}
	switch args[0] {
	case "changed":
		return changed.Run(changed.Options{Args: args[1:], Dir: dir, Env: os.Environ(), Stdout: stdout, Stderr: stderr, Version: version})
	case "init":
		return initcmd.Run(initcmd.Options{Args: args[1:], Dir: dir, Env: os.Environ(), Stdout: stdout, Stderr: stderr})
	case "doctor":
		return doctor.Run(doctor.Options{Args: args[1:], Dir: dir, Env: os.Environ(), Stdout: stdout, Stderr: stderr, Version: version})
	case "version", "--version":
		fmt.Fprintln(stdout, version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "code-intel: unknown command %q\n%s", args[0], usage)
	return 2
}
