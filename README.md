# code-intel (working name)

Runs the tests a change touches before you push, and every test when it cannot tell.

`code-intel` is a small Go binary. It does not parse code and keeps no index. It reads a short
profile committed in your repository, works out which files changed, and hands the selection to the
tools your stack already has: workspace manifests for JavaScript and TypeScript, `go list` for Go,
`vitest related`, `jest --findRelatedTests`, `pytest-testmon`, or plain path rules.

Status: in development. Nothing is released yet.

## The one rule

It never narrows a test run on a weak answer. A file no rule covers, a selector that is missing or
fails, or a change to a lockfile, config or CI file means the full suite, with the reason printed.

## What it does not claim

- It is a selector with a safety rule, and it can still be wrong: a profile can ignore a path that
  matters, and a dependency the selector cannot see is not followed. Keep the full test run in CI on
  every pull request. See [Limitations](#limitations).
- Time saved and defects prevented are unmeasured.

## Install a release

No stable release exists yet. When one does, the install script downloads the archive for your
machine, refuses to install unless its SHA-256 matches the release's `checksums.txt`, and puts the
binary in `~/.local/bin` (or `$CODE_INTEL_INSTALL_DIR`):

```sh
curl -fsSLO https://raw.githubusercontent.com/jeremylongshore/code-intel/main/install.sh
sh install.sh            # the latest stable release
sh install.sh v0.1.0     # a specific release, including a pre-release
```

Read the script before you run it; it is about a hundred lines. On Windows, download the `.zip`
from the releases page.

### What a release contains and how to check it

Each release has one archive per system (Linux, macOS and Windows on amd64 and arm64), an SBOM per
archive, `checksums.txt`, and `checksums.txt.sigstore.json`: a keyless cosign signature over the
checksum file, made by this repository's release workflow. If `cosign` is installed, the install
script verifies it and stops on a failure. By hand:

```sh
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity https://github.com/jeremylongshore/code-intel/.github/workflows/release.yml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
sha256sum --check --ignore-missing checksums.txt
```

The signature shows which workflow run built the files. It does not show the code is correct.

## Install from source

With Go 1.26 or newer:

```sh
git clone https://github.com/jeremylongshore/code-intel && cd code-intel
go install ./cmd/code-intel        # puts code-intel in $(go env GOPATH)/bin
```

The binary uses the Go standard library only and builds with `CGO_ENABLED=0`. It needs `git` on
`PATH` at run time.

## Commands

All four work from any directory inside the repository; paths are always relative to the
repository root.

### `code-intel changed [--print] [--base REF] [--profile FILE] [--files PATH...]`

Selects and runs the tests for the current change.

1. Changed files are `git diff --name-only --no-renames --ignore-submodules=none <merge base of REF
   and HEAD>` (committed, staged and unstaged work) plus untracked files that are not ignored. A
   submodule whose commit moved or whose work tree is dirty is listed as its path, whatever
   `diff.ignoreSubmodules` or `ignore =` in `.gitmodules` says. A rename is listed as its
   old path and its new path, so both are judged. If git fails, or prints anything on stderr while
   listing (an unreadable directory is reported as a warning with exit status 0), the result is the
   full suite with git's message as the reason.
2. Each file is checked in this order: an `ignore` pattern skips it; a `full_triggers` pattern means
   the full suite; otherwise the first rule whose `match` fits takes it; a file no rule takes means
   the full suite.
3. The verdict is printed, then the commands run: builds first, then tests, stopping at the first
   failure and exiting with its exit code.

The base is `--base`, else the `CODE_INTEL_BASE` environment variable, else the profile's `base`,
else `origin/main`. `--files` replaces the git listing with the given paths and implies `--print`.
`--profile` reads another profile file. Relative `--files` and `--profile` arguments are relative to
the repository root, like every other path, wherever you start the command.

Output is one line per fact, each starting with `check-changed: `. Control characters in file
names, rule names and commands (newline, carriage return, tab, escape) are printed as spaces, so a
name cannot print a line of its own:

```
check-changed: verdict: narrowed
check-changed: rule: workspace packages: apps/api packages/store
check-changed: run: pnpm -s build
check-changed: run: pnpm exec vitest run --passWithNoTests apps/api/ packages/store/
```

`verdict:` is `none`, `narrowed` or `full`. `none` and `full` are followed by `reason:`; `narrowed`
by one `rule:` line per rule that selected something. Then comes one `run:` line per command. A rule
that has to run something to decide prints `probe:` or `select:` and the command before the verdict.
A `note:` line says why a pass record was not used.
Arguments are quoted for reading only; nothing is passed through a shell.

`--print` stops there: no build or test command runs and nothing is written to the repository.
Probes and `go list` still run, because the verdict depends on them.

Without `--print`:

- The whole working state (tracked, staged and untracked files) is first staged into a temporary
  index, never your real one, and written as a tree. The changed files are then the difference
  between the merge base and that tree, so what is selected and what a pass record describes are
  one state; an edit made while the tool is deciding is in neither.
- If this exact working state already passed with the same decision, it says so and runs nothing.
  The record is keyed on that tree, the merge base, the verdict, the exact list of commands, the
  profile's bytes and the tool's version. It is a file under `<git dir>/code-intel/passes/`. Files
  that git ignores are not part of the key. A development build (version `dev`) never reads or
  writes a record, and a `note:` line says so. In a
  repository with submodules no record is read or written, and a `note:` line says so: a tree
  records only the commit a submodule points at, not what is in its work tree.
- Each run appends one line to `<git dir>/check-changed.log`: time, branch, verdict, exit code and a
  short detail.

Exit codes: `0` nothing to run or everything passed; `2` a usage, profile or repository error
(nothing was run); otherwise the exit code of the command that failed (`127` if it could not start).

Interrupting it (Ctrl-C, or SIGTERM) passes the signal on to the command that is running, waits for
that command to exit, removes the temporary index and exits with `128` plus the signal number (`130`
for Ctrl-C); nothing further runs and no pass is recorded. A second signal kills the command. With
no command running it removes the temporary index and exits at once. This is tested on Linux only;
on Windows the signal cannot be passed on, but Ctrl-C reaches the command directly.

### `code-intel init [--dry-run] [--force]`

Looks at the repository root and writes a starter `.code-intel.json`, then wires the check in. It
prints every file it writes (`--dry-run` prints them and writes nothing), never commits, and never
changes your git config.

| It finds | It writes |
| --- | --- |
| `pnpm-workspace.yaml`, or `workspaces` in `package.json` | a `js-workspace` rule |
| one `package.json` with `vitest` or `jest` | a `paths` rule: `vitest related --run {files}` or `jest --findRelatedTests {files}` |
| `go.mod` | a `go-packages` rule: `go test {packages}` |
| `pyproject.toml`, `pytest.ini` or `setup.cfg` | a `paths` rule: `pytest --testmon`, used only when `python -c "import testmon"` succeeds |

The package manager is pnpm, yarn or bun when its lockfile is present, else npm. The full suite is
the `package.json` `test` script, `go test ./...` and `pytest`, whichever apply. An existing profile
is kept unless you pass `--force`.

Wiring, each step skipped when it is already done:

- `package.json` gains a `"check:changed": "code-intel changed"` script if it has none. The line is
  inserted as text, so the rest of the file is untouched.
- Pre-push hook: with `.husky/`, a marked block goes into `.husky/pre-push`. With `lefthook.yml`,
  the snippet to add is printed. Otherwise the block goes into `.githooks/pre-push` (created with
  `#!/bin/sh` if missing) and the command `git config core.hooksPath .githooks` is printed for you
  to run. If `core.hooksPath` already points somewhere else, nothing is written and the block is
  printed instead.
- The block is put at the top of the hook, directly after the shebang and any leading comment and
  blank lines, so an `exec` or `exit` further down cannot skip it. A block from an earlier `init` is
  moved there and replaced. The hook is not edited, the block is printed for you to paste, and
  `init` exits `1` when the hook's shebang names something other than `sh`, `bash`, `dash`, `zsh` or
  `ksh` (a hook without a shebang counts as sh), or when its `# >>> code-intel` and
  `# <<< code-intel` lines do not pair up.
- `CLAUDE.md` and `AGENTS.md`, if they exist, gain an "Essential commands" block after the first
  heading. A file whose block markers do not pair up is not edited; the block is printed and `init`
  exits `1`.

The hook block is POSIX sh. For each ref that git is about to push:

- a deletion, a tag, or any ref outside `refs/heads/` is not checked;
- a push to the remote's `main` or `master` is not checked (those two names are fixed; the remote's
  actual default branch is not looked up);
- if the pushed commit is the checked-out commit (`HEAD`), `code-intel changed` runs, once for the
  whole push;
- any other pushed commit stops the push with a line telling you to check that branch out and push
  again. `git push origin feature` while `main` is checked out is stopped, not tested against
  `main`. Nothing is tested in place.

What the check tests is your work tree, not the pushed commit: uncommitted and untracked changes
take part in the test run even though they are not pushed, so a pass can depend on work you have
not committed. If `code-intel` is not installed, the hook stops the push and says so. The block
reads all the push lines and hands them back unchanged, so the rest of the hook can still read them.

Read the starter profile before relying on it. It is a starting point.

### `code-intel doctor [--json]`

Reports the tool version, whether the profile is found and valid (every schema problem with its
JSON path), whether each rule can work on this machine (package roots hold packages, `go` is on
`PATH`, `requires` probes pass), whether a pre-push hook runs the current code-intel block as its
first command (a hook that only mentions `code-intel`, runs the block after other commands, holds an
older block or is not a shell script does not count; `lefthook.yml` counts when it mentions the
check), and whether the documentation block is present. It exits `0` when the profile is valid and
every rule is usable, else `1`; the hook and the documentation block are reported but do not change
the exit code.
`--json` prints one object with `version`, `root`, `profile_path`, `profile_found`,
`profile_valid`, `problems`, `rules`, `hook_wired`, `hook_detail`, `docs_block` and `ok`.

### `code-intel version`

Prints the version. It is `dev` unless set at build time with
`-ldflags "-X main.version=<version>"`.

## Profile

`.code-intel.json` at the repository root, schema version 1:

```json
{
  "version": 1,
  "base": "origin/main",
  "ignore": ["*.md", "000-docs/**", ".beads/**"],
  "full_triggers": ["package.json", "pnpm-lock.yaml", ".github/**"],
  "full": { "build": [["pnpm", "-s", "build"]], "run": [["pnpm", "test"]] },
  "rules": [
    { "name": "workspace packages", "match": ["apps/**", "packages/**"], "backend": "js-workspace",
      "package_roots": ["apps/*", "packages/*"],
      "build": [["pnpm", "-s", "build"]],
      "run": [["pnpm", "exec", "vitest", "run", "--passWithNoTests", "{dirs}"]],
      "also": [["pnpm", "test:integration"]] },
    { "name": "scripts with a test beside them", "match": ["scripts/**"], "backend": "beside",
      "candidates": ["{dir}/test-{base}", "{dir}/{stem}.test{ext}"], "run": [["bash", "{test}"]] },
    { "name": "plugin helper scripts", "match": ["plugin/**/scripts/**"], "backend": "paths",
      "requires": [["python3", "--version"]], "run": [["bash", "plugin/run-all.sh"]] }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `version` | Must be `1`. |
| `base` | The ref changes are measured from. Optional; default `origin/main`. |
| `ignore` | Patterns for files that cannot change a test result. |
| `full_triggers` | Patterns for files that can change any test result. |
| `full.build`, `full.run` | The whole suite. `run` is required: it is what runs whenever the selection is unsure. |
| `rules` | Tried in order; the first rule whose `match` fits a file takes it. May be empty. |
| `rules[].name` | Shown in the output. Must be unique. |
| `rules[].match` | Patterns for the files this rule takes. |
| `rules[].backend` | `paths`, `beside`, `js-workspace` or `go-packages`. |
| `rules[].requires` | Commands that must exit `0` for the rule to be used. |
| `rules[].build` | Commands that run before any test command. |
| `rules[].run`, `rules[].also` | Test commands. `also` runs after `run`. |
| `rules[].package_roots` | `js-workspace` only: patterns for the package directories. |
| `rules[].candidates` | `beside` only: templates for where a file's test lives. |

Every command is an array of non-empty strings: an argv, not a shell line. An unknown field, a
repeated key or a misspelt placeholder is a validation error, not a warning, because a typo would
otherwise quietly loosen a rule. A placeholder is expanded only when it is a whole argument, so a
`{word}` inside a longer argument (`--dir={dirs}`) is a validation error too: the command would
receive the braces literally. Braces that are not a lower-case `{word}`, such as a Go template
`{{.ImportPath}}`, are left alone. `code-intel doctor` lists every problem with its JSON path.

When several rules select something, all builds run first (each once, in the order first seen),
then each rule's `run` and `also` commands in rule order. A command that appears twice runs once.

### Patterns

A pattern is matched against the whole repository-relative path, with `/` between segments.

| In a pattern | Matches |
| --- | --- |
| `*` | any run of characters inside one path segment |
| `?` | exactly one character inside one path segment |
| `**` as a whole segment | any number of segments, including none |
| anything else | itself, case-sensitively |

What follows from that:

- A pattern with no `/` matches entries at the repository root only. `*.md` is root-level Markdown;
  `packages/a/README.md` is not matched. `**/*.md` is Markdown anywhere, root included.
- `docs/**` matches everything under `docs`, at any depth. It does not match a file named `docs`.
- `a/**/b` matches `a/b`, `a/x/b` and `a/x/y/b`.
- `apps/*` matches `apps/api` and not `apps/api/src/a.ts`.
- There is no negation, no `[...]` class and no `{a,b}` list. Patterns that use `!`, `[`, `]`, `{`,
  `}` or `\`, that start or end with `/`, or that use `**` as part of a segment (`a**`) are refused.
  Use `?` to match one of those characters.

## Backends

A backend that cannot answer returns the full suite, with its reason.

### `paths`

If any changed file matches, the rule's commands run. An argv element that is exactly `{files}`
expands to the matching changed files, one argument each. A path that starts with `-` is passed as
`./<path>`, so a file named `--config=x.ts` reaches the command as a file, not an option. A rule that uses `{files}` cannot be asked
about a file that no longer exists, so a deleted file under such a rule means the full suite.

`requires` works with every backend: each probe runs first, and a probe that exits non-zero or
cannot be started means the full suite, with the reason `rule <name>: <probe> failed`.

### `beside`

For each matching changed file, every `candidates` template is filled in and each one that exists is
selected: `{dir}` is the file's directory, `{base}` its name, `{stem}` the name without its last
extension, `{ext}` that extension with its dot. A changed file that is itself shaped like a
candidate (`scripts/test-foo.sh` for `{dir}/test-{base}`) is its own test. A changed file with no
existing test means the full suite (`<file> has no test beside it`). A command with `{test}` runs
once per selected test; one with `{tests}` runs once with all of them. A test path that starts with
`-` is passed as `./<path>`.

### `js-workspace`

Packages are the directories that match `package_roots` and contain a `package.json`
(`node_modules` is skipped). A directory reached through a symlink is not followed, and patterns are
followed at most 64 directories deep; a change in a package found neither way is under no package,
so it means the full suite. Each changed file belongs to the package with the longest matching
directory. The dependency graph is read from the manifests: a package depends on another when the
other's `name` is a key in its `dependencies`, `devDependencies`, `peerDependencies` or
`optionalDependencies`. The changed packages and everything that depends on them, directly or not,
are selected. `{dirs}` expands to the selected directories, each with a trailing `/` (and a leading
`./` when the directory starts with `-`); `{names}` to their package names; `{filters}` to
`--filter <name>` pairs. A selected package whose name starts with `-` means the full suite when
the rule uses `{names}` or `{filters}`, because a name has no spelling that keeps it from being read
as an option.

Full suite instead when: a file sits in a package-shaped directory that has no `package.json` (a
package was added or removed); a file is under no package; any manifest in the workspace is
unreadable, not valid JSON, unnamed, or shares its name with another.

The root `package.json` is not a workspace package here. If root-level tests depend on workspace
packages, run them from `also`.

### `go-packages`

Runs `go list -json ./...` at the repository root, with `GOPROXY=off` so that listing downloads
nothing. Each changed file belongs to the listed package whose directory is its nearest ancestor.
Those packages and every package that imports them, directly or not (`Imports`, `TestImports`,
`XTestImports`), are selected. `{packages}` expands to their import paths, sorted (an import path
that starts with `-` means the full suite). Full suite
instead when `go list` fails, a changed file is under no listed package, a changed file sits below
a directory with its own `go.mod` before any listed package is reached (a nested module, whose
packages `go list` at the root does not report), or a changed file is a `go.mod`, `go.sum`,
`go.work` or `go.work.sum` anywhere. Packages excluded by
build constraints on the current platform are not listed, so the selection is for this platform.

## Supported stacks

"Tested by fixtures" means the backend is exercised by this repository's test suite against
temporary repositories and stand-in commands. "Used in a real repository" would mean a repository
depends on it for its pre-push check. No backend has reached that yet.

| Stack | Backend | Status |
| --- | --- | --- |
| pnpm, npm, yarn or bun workspace | `js-workspace` | tested by fixtures |
| single package with vitest or jest | `paths` with `{files}` | tested by fixtures; the starter commands have not been run against a real vitest or jest |
| Go module | `go-packages` | tested by fixtures with a stand-in `go list`; this repository's own profile uses it |
| Python with pytest-testmon | `paths` with `requires` | tested by fixtures; the starter commands have not been run against a real pytest |
| a script with its test next to it | `beside` | tested by fixtures |

The CI workflow builds and tests on Linux, macOS and Windows. So far the tests have only been run
on Linux; macOS and Windows have been cross-compiled, not run. The hook block is POSIX sh, which on
Windows means the sh that ships with Git for Windows.

## Trust model

The binary runs only the commands written in the repository's committed profile, prints each one
before running it, and downloads nothing. Treat a profile the way you treat that repository's test
script.

In detail:

- Commands are argv arrays started directly. Nothing is given to a shell by this tool, so a file
  name or a placeholder value cannot become shell syntax. One exception is outside its control: on
  Windows, a command that resolves to a `.cmd` or `.bat` file (the shims `npm`, `pnpm` and `yarn`
  install are such files) is run by Go through `cmd.exe`, which applies its own parsing to the
  arguments. Expanded paths that start with `-` get a `./` prefix
  and expanded names that start with `-` mean the full suite, so they cannot become options either.
- Besides the profile's commands, the tool itself starts only `git` and, for a `go-packages` rule,
  `go list -json ./...` with the module proxy switched off. It opens no network connection itself.
  The commands in your profile can do whatever they do, and in a partial clone git may fetch
  objects it is missing.
- git exports variables such as `GIT_DIR` and `GIT_INDEX_FILE` to hooks. A test that runs
  `git init` or `git commit` in a fixture would inherit them and act on your real repository. The
  tool removes every one of those variables (the list `git rev-parse --local-env-vars` prints)
  before it runs git or any command.
- Your index is never written: the working state is staged into a temporary copy. On every run
  without `--print`, `git add -A` into that copy stores objects for untracked files (and for
  modified tracked files) in the repository's object store, as `git add` would; `git gc` removes
  them once nothing refers to them. `--print` stores nothing.
- It writes inside the git directory only: `check-changed.log` and `code-intel/passes/`. `init` is
  the one command that writes into the work tree, and it prints each file.

## Limitations

Known gaps, in plain words. None of them makes a run narrower than the profile allows except where
it says so.

- **Files marked `assume-unchanged` or `skip-worktree`** (`git update-index --assume-unchanged`) are
  reported by git as unchanged whatever is in them, so an edit to one is not seen and can lead to
  `verdict: none` or a narrower selection. This is not detected. Clear the flag
  (`git update-index --no-assume-unchanged <file>`) on files you edit.
- **The pass key does not include the toolchain or the environment.** A pass recorded with one
  version of Node, Go, Python or a test runner, or with one set of environment variables, is reused
  after any of those change, as long as the working state, merge base, profile, decision and tool
  version are the same.
- **The pass directory is never pruned.** `<git dir>/code-intel/passes/` gains one small file per
  passing working state and is never cleaned up by the tool. Deleting it is safe; the next run of
  each state then runs its tests again.
- **Long `{files}` lists can exceed the operating system's command-line limit** (about 32,000
  characters on Windows, larger elsewhere). The command then fails to start, `changed` exits `127`
  and the push is stopped: it fails closed rather than narrowing, but it does not fall back to the
  full suite on its own.
- **Windows `.cmd` and `.bat` commands run through `cmd.exe`**, as described in the trust model.
- **The pre-push hook tests the work tree, not the pushed commit**, as described under `init`; it
  stops a push of any commit other than `HEAD` rather than testing it.

## License

Apache-2.0. See [LICENSE](LICENSE).
