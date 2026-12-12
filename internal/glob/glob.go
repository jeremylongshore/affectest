// Package glob matches repo-relative slash paths against profile patterns.
//
// A pattern is matched against the whole path, segment by segment. A star
// matches any run of characters inside one segment, a question mark matches
// exactly one character inside one segment, and a segment that is exactly two
// stars matches any number of segments, including none.
//
// A trailing two-star segment needs at least one segment, so "docs/**" matches
// everything under docs but not a file named docs. Matching is case-sensitive.
package glob

import (
	"errors"
	"strings"
)

// Match reports whether name (a slash-separated path) matches pattern.
func Match(pattern, name string) bool {
	return matchPath(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

// MatchAny reports whether name matches at least one of the patterns.
func MatchAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if Match(p, name) {
			return true
		}
	}
	return false
}

func matchPath(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			if len(rest) == 0 {
				return len(name) > 0
			}
			for i := 0; i <= len(name); i++ {
				if matchPath(rest, name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 || !MatchSegment(pat[0], name[0]) {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}

// MatchSegment matches one path segment against a pattern segment.
func MatchSegment(pattern, segment string) bool {
	p, s := []rune(pattern), []rune(segment)
	pi, si, star, mark := 0, 0, -1, 0
	for si < len(s) {
		switch {
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, si
			pi++
		case pi < len(p) && (p[pi] == '?' || p[pi] == s[si]):
			pi++
			si++
		case star >= 0:
			mark++
			pi, si = star+1, mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// HasWildcard reports whether a pattern segment contains * or ?.
func HasWildcard(segment string) bool {
	return strings.ContainsAny(segment, "*?")
}

// Validate rejects patterns that would not mean what their author expects.
func Validate(pattern string) error {
	if pattern == "" {
		return errors.New("pattern is empty")
	}
	if strings.HasPrefix(pattern, "!") {
		return errors.New("negation with ! is not supported")
	}
	if strings.ContainsAny(pattern, `\[]{}`) {
		return errors.New(`only *, ** and ? are special; \ [ ] { } are not supported (use ? to match one of them)`)
	}
	for _, seg := range strings.Split(pattern, "/") {
		switch {
		case seg == "":
			return errors.New("empty path segment (no leading, trailing or doubled /)")
		case seg == "." || seg == "..":
			return errors.New("patterns are relative to the repository root; . and .. are not allowed")
		case strings.Contains(seg, "**") && seg != "**":
			return errors.New("** must be a whole path segment")
		}
	}
	return nil
}
