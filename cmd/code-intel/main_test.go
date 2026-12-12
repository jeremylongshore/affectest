package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	cases := []struct {
		args []string
		code int
		want string
	}{
		{[]string{"version"}, 0, "dev\n"},
		{[]string{"--version"}, 0, "dev\n"},
		{[]string{"help"}, 0, "usage: code-intel <command>"},
		{[]string{"changed", "--help"}, 0, "usage: code-intel changed"},
		{[]string{"init", "--help"}, 0, "usage: code-intel init"},
		{[]string{"doctor", "--help"}, 0, "usage: code-intel doctor"},
		{nil, 2, "usage: code-intel <command>"},
		{[]string{"bogus"}, 2, `unknown command "bogus"`},
		{[]string{"changed", "--bogus"}, 2, "unknown argument: --bogus"},
	}
	for _, c := range cases {
		var out bytes.Buffer
		if code := run(c.args, &out, &out); code != c.code || !strings.Contains(out.String(), c.want) {
			t.Errorf("code-intel %v: exit %d, want %d and %q\n%s", c.args, code, c.code, c.want, out.String())
		}
	}
}
