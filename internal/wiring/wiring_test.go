package wiring

import (
	"strings"
	"testing"
)

func TestUpsertIsIdempotent(t *testing.T) {
	for name, start := range map[string]string{
		"empty":               "",
		"existing hook":       "#!/bin/sh\necho before\n",
		"no trailing newline": "#!/bin/sh\necho before",
	} {
		once := Upsert(start, HookBegin, HookEnd, HookBlock)
		twice := Upsert(once, HookBegin, HookEnd, HookBlock)
		if once != twice {
			t.Errorf("%s: a second upsert changed the file", name)
		}
		if strings.Count(once, HookBegin) != 1 || !strings.HasPrefix(once, strings.TrimSuffix(start, "\n")) || !strings.HasSuffix(once, HookEnd+"\n") {
			t.Errorf("%s: unexpected result:\n%s", name, once)
		}
	}
	old := "#!/bin/sh\n\n" + HookBegin + "\nold body\n" + HookEnd + "\necho after\n"
	got := Upsert(old, HookBegin, HookEnd, HookBlock)
	if strings.Contains(got, "old body") || !strings.HasSuffix(got, HookEnd+"\necho after\n") || !strings.HasPrefix(got, "#!/bin/sh\n\n"+HookBegin) {
		t.Errorf("an existing block must be replaced in place:\n%s", got)
	}
}

func TestHookBlockShape(t *testing.T) {
	for _, want := range []string{
		"while read -r code_intel_local_ref code_intel_local_sha code_intel_remote_ref _; do",
		"refs/heads/main | refs/heads/master)",
		"*[!0]*) ;;",
		"code-intel changed || exit $?",
	} {
		if !strings.Contains(HookBlock, want) {
			t.Errorf("hook block is missing %q", want)
		}
	}
	for _, bashism := range []string{"[[", "mapfile", "local ", "function ", "$(<"} {
		if strings.Contains(HookBlock, bashism) {
			t.Errorf("hook block must be POSIX sh, found %q", bashism)
		}
	}
	if !MentionsCheck(HookBlock) || MentionsCheck("#!/bin/sh\nnpm test\n") {
		t.Error("MentionsCheck is wrong")
	}
}

func TestUpsertDocs(t *testing.T) {
	cases := []struct{ name, in, wantPrefix, wantSuffix string }{
		{"after the first heading", "# Title\n\nIntro.\n\n## Build\n", "# Title\n\n" + DocsBegin, DocsEnd + "\n\nIntro.\n\n## Build\n"},
		{"heading only", "# Title\n", "# Title\n\n" + DocsBegin, DocsEnd + "\n"},
		{"heading without newline", "# Title", "# Title\n\n" + DocsBegin, DocsEnd + "\n"},
		{"front matter before the heading", "---\nname: x\n---\n# Title\ntext\n", "---\nname: x\n---\n# Title\n\n" + DocsBegin, DocsEnd + "\n\ntext\n"},
		{"a fenced comment is not a heading", "```sh\n# not a heading\n```\n# Real\nbody\n", "```sh\n# not a heading\n```\n# Real\n\n" + DocsBegin, DocsEnd + "\n\nbody\n"},
		{"no heading", "just text\n", DocsBegin, DocsEnd + "\n\njust text\n"},
		{"empty", "", DocsBegin, DocsEnd + "\n"},
	}
	for _, c := range cases {
		got := UpsertDocs(c.in)
		if !strings.HasPrefix(got, c.wantPrefix) || !strings.HasSuffix(got, c.wantSuffix) {
			t.Errorf("%s: got\n%s", c.name, got)
		}
		if again := UpsertDocs(got); again != got {
			t.Errorf("%s: a second insert changed the file", c.name)
		}
		if !HasDocsBlock(got) || strings.Count(got, "code-intel changed --print") != 1 {
			t.Errorf("%s: block missing or duplicated", c.name)
		}
	}
	if !strings.Contains(DocsBlock, "## Essential commands") || !strings.Contains(DocsBlock, "```sh\ncode-intel changed\n```") {
		t.Error("the block must hold the literal command")
	}
}
