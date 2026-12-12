package profile

import (
	"encoding/json"
	"strings"
)

// Marshal writes the profile the way a person would: two-space indent, one
// command per line, short lists on one line. init uses it for starter profiles.
func (p *Profile) Marshal() []byte {
	var b strings.Builder
	b.WriteString("{\n")
	b.WriteString(`  "version": 1,` + "\n")
	if p.Base != "" {
		b.WriteString(`  "base": ` + quote(p.Base) + ",\n")
	}
	b.WriteString(`  "ignore": ` + stringList(p.Ignore, "  ") + ",\n")
	b.WriteString(`  "full_triggers": ` + stringList(p.FullTriggers, "  ") + ",\n")
	b.WriteString(`  "full": {` + "\n")
	if len(p.Full.Build) > 0 {
		b.WriteString(`    "build": ` + commandList(p.Full.Build, "    ") + ",\n")
	}
	b.WriteString(`    "run": ` + commandList(p.Full.Run, "    ") + "\n  },\n")
	if len(p.Rules) == 0 {
		b.WriteString(`  "rules": []` + "\n}\n")
		return []byte(b.String())
	}
	b.WriteString(`  "rules": [` + "\n")
	for i, r := range p.Rules {
		fields := []string{
			`"name": ` + quote(r.Name),
			`"match": ` + stringList(r.Match, "      "),
			`"backend": ` + quote(r.Backend),
		}
		if len(r.PackageRoots) > 0 {
			fields = append(fields, `"package_roots": `+stringList(r.PackageRoots, "      "))
		}
		if len(r.Candidates) > 0 {
			fields = append(fields, `"candidates": `+stringList(r.Candidates, "      "))
		}
		for _, f := range []struct {
			key  string
			cmds [][]string
		}{{"requires", r.Requires}, {"build", r.Build}, {"run", r.Run}, {"also", r.Also}} {
			if len(f.cmds) > 0 {
				fields = append(fields, quote(f.key)+": "+commandList(f.cmds, "      "))
			}
		}
		b.WriteString("    {\n      " + strings.Join(fields, ",\n      ") + "\n    }")
		if i < len(p.Rules)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("  ]\n}\n")
	return []byte(b.String())
}

func quote(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func inline(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func stringList(items []string, indent string) string {
	if one := inline(items); len(one) <= 80 {
		return one
	}
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = indent + "  " + quote(s)
	}
	return "[\n" + strings.Join(quoted, ",\n") + "\n" + indent + "]"
}

func commandList(cmds [][]string, indent string) string {
	if len(cmds) == 1 {
		return "[" + inline(cmds[0]) + "]"
	}
	lines := make([]string, len(cmds))
	for i, c := range cmds {
		lines[i] = indent + "  " + inline(c)
	}
	return "[\n" + strings.Join(lines, ",\n") + "\n" + indent + "]"
}
