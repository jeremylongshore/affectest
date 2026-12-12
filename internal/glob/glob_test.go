package glob

import "testing"

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		// A pattern with no slash matches root-level entries only.
		{"*.md", "README.md", true},
		{"*.md", "docs/README.md", false},
		{"*.md", "packages/a/README.md", false},
		{"LICENSE", "LICENSE", true},
		{"LICENSE", "LICENSE.txt", false},
		{"LICENSE", "sub/LICENSE", false},
		{"package.json", "packages/a/package.json", false},

		// * stays inside one segment.
		{"apps/*", "apps/api", true},
		{"apps/*", "apps/api/src/a.ts", false},
		{"apps/*/package.json", "apps/api/package.json", true},
		{"apps/*/package.json", "apps/api/src/package.json", false},
		{"tsconfig*.json", "tsconfig.json", true},
		{"tsconfig*.json", "tsconfig.base.json", true},
		{"tsconfig*.json", "tsconfig/base.json", false},
		{"*", "a", true},
		{"*", "a/b", false},
		{"a*b*c", "abc", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbY", false},
		{"*.test.ts", ".test.ts", true},

		// ? is exactly one character, never a slash.
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{"a?c", "abbc", false},
		{"a?c", "a/c", false},
		{"?", "é", true},
		{"app/?id?/page.tsx", "app/[id]/page.tsx", true},

		// ** spans any number of segments, including none.
		{"**/*.md", "README.md", true},
		{"**/*.md", "a/b/c/README.md", true},
		{"**/*.md", "a/b/c/README.txt", false},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"a/**/b", "a/x/y/c", false},
		{"a/**/b", "b", false},
		{"**/testdata/**", "testdata/x", true},
		{"**/testdata/**", "pkg/testdata/a/b", true},
		{"**/testdata/**", "pkg/testdata", false},
		{"plugin/**/scripts/**", "plugin/skills/x/scripts/a.sh", true},
		{"plugin/**/scripts/**", "plugin/scripts/a.sh", true},
		{"plugin/**/scripts/**", "plugin/skills/x/a.sh", false},
		{"**/**/a", "a", true},

		// A trailing /** is everything under a directory, not the directory name itself.
		{"docs/**", "docs/a.md", true},
		{"docs/**", "docs/a/b/c.md", true},
		{"docs/**", "docs", false},
		{"docs/**", "docs2/a.md", false},
		{"docs/**", "x/docs/a.md", false},
		{".github/**", ".github/workflows/ci.yml", true},
		{"**", "a", true},
		{"**", "a/b/c", true},

		// Everything else is literal, and matching is case-sensitive.
		{"a.b", "a.b", true},
		{"a.b", "aXb", false},
		{"Makefile", "makefile", false},
		{"a+b", "a+b", true},
		{"scripts/test-*.sh", "scripts/test-foo.sh", true},
		{"scripts/test-*.sh", "scripts/eval/test-foo.sh", false},
		{"a", "", false},
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.name); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

func TestMatchAny(t *testing.T) {
	if !MatchAny([]string{"*.md", "docs/**"}, "docs/a.txt") {
		t.Error("expected docs/a.txt to match one pattern")
	}
	if MatchAny(nil, "a") {
		t.Error("no patterns must match nothing")
	}
}

func TestValidate(t *testing.T) {
	good := []string{"*.md", "docs/**", "**/*.go", "a/**/b", "**", "tsconfig*.json", "a?c", ".github/**", "a b/c"}
	for _, p := range good {
		if err := Validate(p); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", p, err)
		}
	}
	bad := []string{"", "/abs", "a/", "a//b", "./a", "../a", "a/../b", "a**", "**b/c", "a/b**c",
		"!docs/**", `a\b`, "[ab].go", "*.{ts,tsx}"}
	for _, p := range bad {
		if err := Validate(p); err == nil {
			t.Errorf("Validate(%q) = nil, want an error", p)
		}
	}
}
