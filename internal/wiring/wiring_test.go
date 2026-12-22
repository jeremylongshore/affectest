package wiring

import (
	"os"
	"os/exec"
	"path/filepath"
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
		"affectest_stdin=$(cat)",
		"refs/heads/main | refs/heads/master) continue ;;",
		"*[!0]*) ;;",
		"affectest changed </dev/null || exit $?",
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
		if !HasDocsBlock(got) || strings.Count(got, "affectest changed --print") != 1 {
			t.Errorf("%s: block missing or duplicated", c.name)
		}
	}
	if !strings.Contains(DocsBlock, "## Essential commands") || !strings.Contains(DocsBlock, "```sh\naffectest changed\n```") {
		t.Error("the block must hold the literal command")
	}
}

func TestPlaceHook(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", HookBlock},
		{"shebang only", "#!/bin/sh\n", "#!/bin/sh\n" + HookBlock},
		{"shebang without newline", "#!/bin/sh", "#!/bin/sh\n" + HookBlock},
		{"before the first command", "#!/bin/sh\necho mine\n", "#!/bin/sh\n" + HookBlock + "\necho mine\n"},
		{"after leading comments and blank lines", "#!/usr/bin/env bash\n# mine\n\nexec lefthook run pre-push\n", "#!/usr/bin/env bash\n# mine\n\n" + HookBlock + "\nexec lefthook run pre-push\n"},
		{"husky without a shebang", "npm run lint\n", HookBlock + "\nnpm run lint\n"},
		{"an appended block moves up", "#!/bin/sh\nexec x\n\n" + HookBegin + "\nold\n" + HookEnd + "\n", "#!/bin/sh\n" + HookBlock + "\nexec x\n\n"},
		{"env -S", "#!/usr/bin/env -S bash -e\nrun\n", "#!/usr/bin/env -S bash -e\n" + HookBlock + "\nrun\n"},
		{"zsh", "#!/bin/zsh\nrun\n", "#!/bin/zsh\n" + HookBlock + "\nrun\n"},
	}
	for _, c := range cases {
		got, err := PlaceHook(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: %v\ngot:\n%s\nwant:\n%s", c.name, err, got, c.want)
			continue
		}
		if again, err := PlaceHook(got); err != nil || again != got {
			t.Errorf("%s: a second placement changed the hook (%v):\n%s", c.name, err, again)
		}
		if ok, why := HookFirst(got); !ok {
			t.Errorf("%s: doctor would reject the placed hook: %s", c.name, why)
		}
	}
	for name, in := range map[string]string{
		"python":         "#!/usr/bin/env python3\n",
		"node":           "#!/usr/bin/node\n",
		"bare #!":        "#!\n",
		"orphan start":   "#!/bin/sh\n" + HookBegin + "\nmine\n",
		"orphan end":     "#!/bin/sh\nmine\n" + HookEnd + "\n",
		"end then start": "#!/bin/sh\n" + HookEnd + "\nmine\n" + HookBegin + "\n",
		"two blocks":     HookBlock + HookBlock,
	} {
		if got, err := PlaceHook(in); err == nil {
			t.Errorf("%s: must be refused, got:\n%s", name, got)
		}
		if ok, _ := HookFirst(in); ok {
			t.Errorf("%s: doctor must not call it wired", name)
		}
	}
}

func TestHookFirst(t *testing.T) {
	for name, c := range map[string]struct {
		hook string
		ok   bool
	}{
		"placed":                 {"#!/bin/sh\n" + HookBlock + "\nnpm test\n", true},
		"no trailing newline":    {"#!/bin/sh\n" + strings.TrimSuffix(HookBlock, "\n"), true},
		"after a command":        {"#!/bin/sh\nnpm test\n" + HookBlock, false},
		"after exec":             {"#!/bin/sh\nexec npm test\n" + HookBlock, false},
		"a mention only":         {"#!/bin/sh\naffectest changed\n", false},
		"an edited block":        {"#!/bin/sh\n" + strings.Replace(HookBlock, "exit 1", "exit 0", 1), false},
		"in a non-shell hook":    {"#!/usr/bin/env python3\n" + HookBlock, false},
		"no hook content at all": {"", false},
	} {
		if ok, why := HookFirst(c.hook); ok != c.ok || why == "" {
			t.Errorf("%s: HookFirst = %v (%s), want %v", name, ok, why, c.ok)
		}
	}
}

// Repositories that shellcheck their hooks must not get warnings from the
// block init writes into them.
func TestHookBlockPassesShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck is not installed")
	}
	path := filepath.Join(t.TempDir(), "pre-push")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+HookBlock), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(sc, "--shell=sh", "--severity=style", path).CombinedOutput()
	if err != nil {
		t.Fatalf("shellcheck reports problems in the hook block:\n%s", out)
	}
}
