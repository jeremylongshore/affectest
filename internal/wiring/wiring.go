// Package wiring holds the text init adds to a repository (the pre-push hook
// block and the documentation block) and the checks doctor uses to find it.
package wiring

import (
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
// stdin: <local ref> <local sha> <remote ref> <remote sha>. The check runs
// only when a branch other than main or master is pushed and not deleted.
const HookBlock = HookBegin + `
# Runs the tests this push touches, and the full suite when unsure.
# Skipped for main, master, tags and deletions. Written by "code-intel init".
code_intel_check=0
while read -r code_intel_local_ref code_intel_local_sha code_intel_remote_ref _; do
	case "$code_intel_local_sha" in
	*[!0]*) ;;
	*) continue ;;
	esac
	case "$code_intel_local_ref" in
	refs/heads/main | refs/heads/master) continue ;;
	esac
	case "$code_intel_remote_ref" in
	refs/heads/main | refs/heads/master) ;;
	refs/heads/*) code_intel_check=1 ;;
	esac
done
if [ "$code_intel_check" = 1 ]; then
	if ! command -v code-intel >/dev/null 2>&1; then
		echo "pre-push: code-intel is not installed, so the changed tests cannot run" >&2
		exit 1
	fi
	code-intel changed || exit $?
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

// HasDocsBlock reports whether the documentation block is present.
func HasDocsBlock(content string) bool {
	return strings.Contains(content, DocsBegin) && strings.Contains(content, DocsEnd)
}

// MentionsCheck reports whether a hook or hook configuration runs the check.
func MentionsCheck(content string) bool {
	return strings.Contains(content, "code-intel") || strings.Contains(content, "check:changed")
}
