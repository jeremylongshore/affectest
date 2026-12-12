// Package wiring holds the text init adds to a repository (the pre-push hook
// block and the documentation block) and the checks doctor uses to find it.
package wiring

import (
	"fmt"
	"path"
	"strings"
)

// Markers make both blocks replaceable in place, so init can be run again.
const (
	HookBegin = "# >>> code-intel"
	HookEnd   = "# <<< code-intel"
	DocsBegin = "<!-- >>> code-intel -->"
	DocsEnd   = "<!-- <<< code-intel -->"
)

// HookBlock is POSIX sh. git gives a pre-push hook one line per pushed ref on
// stdin: <local ref> <local sha> <remote ref> <remote sha>. The check tests
// the checked-out work tree, so it can vouch only for a pushed commit that is
// HEAD. For each pushed branch:
//
//   - a deletion, a tag or any ref outside refs/heads/ is skipped;
//   - a push to the remote's main or master (the default branch) is skipped;
//   - a commit that is HEAD runs the check once;
//   - any other commit blocks the push: it was never tested here.
//
// The block reads all of stdin, then hands it back unchanged (exec with a
// here-document) so whatever follows in the hook can read the same lines.
const HookBlock = HookBegin + `
# Runs the tests this push touches, and the full suite when unsure.
# Written by "code-intel init". It tests the checked-out work tree, so a
# pushed branch whose commit is not HEAD stops the push. Pushes to main or
# master, tags and deletions are not checked.
code_intel_stdin=$(cat)
code_intel_head=$(git rev-parse --verify --quiet HEAD) || code_intel_head=
code_intel_check=0
code_intel_block=0
while read -r code_intel_local_ref code_intel_local_sha code_intel_remote_ref code_intel_remote_sha; do
	case "$code_intel_local_sha" in
	*[!0]*) ;;
	*) continue ;;
	esac
	case "$code_intel_remote_ref" in
	refs/heads/main | refs/heads/master) continue ;;
	refs/heads/*) ;;
	*) continue ;;
	esac
	if [ "$code_intel_local_sha" = "$code_intel_head" ]; then
		code_intel_check=1
	else
		echo "pre-push: ${code_intel_local_ref#refs/heads/} is not the checked-out commit, and code-intel tests only the checked-out work tree. Check it out and push again." >&2
		code_intel_block=1
	fi
done <<code_intel_eof
$code_intel_stdin
code_intel_eof
if [ "$code_intel_block" = 1 ]; then
	exit 1
fi
if [ "$code_intel_check" = 1 ]; then
	if ! command -v code-intel >/dev/null 2>&1; then
		echo "pre-push: code-intel is not installed, so the changed tests cannot run" >&2
		exit 1
	fi
	code-intel changed </dev/null || exit $?
fi
if [ -n "$code_intel_stdin" ]; then
	exec <<code_intel_eof
$code_intel_stdin
code_intel_eof
else
	exec </dev/null
fi
` + HookEnd + "\n"

// DocsBlock tells people and agents the one command to run before a push.
const DocsBlock = DocsBegin + `
## Essential commands

Before every push, run the tests this change touches. The full suite runs
whenever the selection is unsure, and the reason is printed.

` + "```sh\ncode-intel changed\n```" + `

To see what would run and why, without running anything:

` + "```sh\ncode-intel changed --print\n```" + `
` + DocsEnd + "\n"

// Upsert puts block (which starts with begin and ends with end) into content:
// in place of an existing block, otherwise at the end.
func Upsert(content, begin, end, block string) string {
	if start := strings.Index(content, begin); start >= 0 {
		if stop := strings.Index(content[start:], end); stop >= 0 {
			rest := strings.TrimPrefix(content[start+stop+len(end):], "\n")
			return content[:start] + block + rest
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if content != "" {
		content += "\n"
	}
	return content + block
}

// UpsertDocs puts the documentation block directly after the first top-level
// "# " heading that is not inside a code fence, or replaces an existing block.
func UpsertDocs(content string) string {
	if strings.Contains(content, DocsBegin) && strings.Contains(content, DocsEnd) {
		return Upsert(content, DocsBegin, DocsEnd, DocsBlock)
	}
	lines := strings.SplitAfter(content, "\n")
	fenced := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(line, "# ") {
			if !strings.HasSuffix(line, "\n") {
				lines[i] += "\n"
			}
			before := strings.Join(lines[:i+1], "")
			after := strings.TrimLeft(strings.Join(lines[i+1:], ""), "\r\n")
			if after != "" {
				after = "\n" + after
			}
			return before + "\n" + DocsBlock + after
		}
	}
	if content == "" {
		return DocsBlock
	}
	return DocsBlock + "\n" + content
}

// POSIXShells are the interpreters a hook may name in its shebang for the
// block to be put into it. A hook without a shebang is run by sh.
var POSIXShells = []string{"sh", "bash", "dash", "zsh", "ksh"}

// hookShell returns the interpreter a hook's shebang names ("sh" when there
// is none) and whether the block can run in it.
func hookShell(content string) (string, bool) {
	if !strings.HasPrefix(content, "#!") {
		return "sh", true
	}
	first, _, _ := strings.Cut(content, "\n")
	fields := strings.Fields(strings.TrimSpace(first[2:]))
	if len(fields) == 0 {
		return "#!", false
	}
	interp := path.Base(fields[0])
	if interp == "env" {
		interp = ""
		for _, f := range fields[1:] {
			if !strings.HasPrefix(f, "-") && !strings.Contains(f, "=") {
				interp = path.Base(f)
				break
			}
		}
	}
	for _, sh := range POSIXShells {
		if interp == sh {
			return interp, true
		}
	}
	return strings.TrimSpace(first), false
}

func trimEOL(line string) string { return strings.TrimRight(line, "\r\n") }

// hookMarkers finds the block's marker lines. It is an error unless there is
// no block, or exactly one start line followed later by one end line.
func hookMarkers(lines []string) (begin, end int, err error) {
	begin, end = -1, -1
	begins, ends := 0, 0
	for i, line := range lines {
		switch trimEOL(line) {
		case HookBegin:
			begins++
			begin = i
		case HookEnd:
			ends++
			end = i
		}
	}
	switch {
	case begins == 0 && ends == 0:
		return -1, -1, nil
	case begins == 1 && ends == 1 && begin < end:
		return begin, end, nil
	}
	return -1, -1, fmt.Errorf("its code-intel markers do not pair up (%d %q line(s), %d %q line(s))", begins, HookBegin, ends, HookEnd)
}

// header is the number of leading lines that run nothing: the shebang,
// comments and blank lines, up to the block's start marker if there is one.
func header(lines []string) int {
	n := 0
	for n < len(lines) {
		trimmed := strings.TrimSpace(lines[n])
		if trimEOL(lines[n]) == HookBegin || (trimmed != "" && !strings.HasPrefix(trimmed, "#")) {
			break
		}
		n++
	}
	return n
}

// PlaceHook returns the hook with the block as its first command: directly
// after the shebang and any leading comment and blank lines, so an exec or
// exit further down cannot skip it. An existing block is moved there and
// replaced. It refuses, returning an error and leaving the caller to print
// the block, when the hook's shebang names an interpreter that is not a
// POSIX shell or when the markers do not pair up (editing then could delete
// the user's own lines).
func PlaceHook(content string) (string, error) {
	if interp, ok := hookShell(content); !ok {
		return "", fmt.Errorf("it starts with %q, which is not a POSIX shell (%s)", interp, strings.Join(POSIXShells, ", "))
	}
	lines := strings.SplitAfter(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	begin, end, err := hookMarkers(lines)
	if err != nil {
		return "", err
	}
	if begin >= 0 {
		stop := end + 1
		if stop < len(lines) && strings.TrimSpace(lines[stop]) == "" {
			stop++ // the blank line PlaceHook puts after the block
		}
		lines = append(append([]string{}, lines[:begin]...), lines[stop:]...)
	}
	n := header(lines)
	head := strings.Join(lines[:n], "")
	if head != "" && !strings.HasSuffix(head, "\n") {
		head += "\n"
	}
	rest := strings.Join(lines[n:], "")
	if rest != "" {
		rest = "\n" + rest
	}
	return head + HookBlock + rest, nil
}

// HookFirst reports whether a hook runs the current block before anything
// else, and if not, why.
func HookFirst(content string) (bool, string) {
	if interp, ok := hookShell(content); !ok {
		return false, fmt.Sprintf("it starts with %q, which is not a POSIX shell, so the block cannot run", interp)
	}
	lines := strings.SplitAfter(content, "\n")
	begin, end, err := hookMarkers(lines)
	switch {
	case err != nil:
		return false, err.Error()
	case begin < 0:
		return false, "it has no code-intel block"
	case header(lines) != begin:
		return false, "the code-intel block is not the first command, so the lines before it can skip it"
	case strings.Join(lines[begin:end+1], "") != strings.TrimSuffix(HookBlock, "\n")+lineEnding(lines[end]):
		return false, "the code-intel block is not the current one"
	}
	return true, "runs the check first"
}

func lineEnding(line string) string { return line[len(trimEOL(line)):] }

// DocsMarkersOK reports whether the documentation markers pair up: none at
// all, or one start line before one end line. Anything else is left alone,
// because replacing "from the first start to the next end" could delete the
// user's own text.
func DocsMarkersOK(content string) bool {
	begins, ends := strings.Count(content, DocsBegin), strings.Count(content, DocsEnd)
	return (begins == 0 && ends == 0) || (begins == 1 && ends == 1 && strings.Index(content, DocsBegin) < strings.Index(content, DocsEnd))
}

// HasDocsBlock reports whether the documentation block is present.
func HasDocsBlock(content string) bool {
	return strings.Contains(content, DocsBegin) && strings.Contains(content, DocsEnd)
}

// MentionsCheck reports whether a hook or hook configuration runs the check.
func MentionsCheck(content string) bool {
	return strings.Contains(content, "code-intel") || strings.Contains(content, "check:changed")
}
