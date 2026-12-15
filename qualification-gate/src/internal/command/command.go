// Package command shares direct command parsing between the gate and its plan checker.
package command

import "strings"

// Words splits a command run without a shell: words apart by spaces, a
// word with spaces in "double quotes". Nil for anything a shell would read
// differently, so that what runs is what the step list says.
func Words(cmd string) []string {
	if strings.ContainsAny(cmd, "|&;<>()$`%^!*?'\n\r\t") || strings.Count(cmd, `"`)%2 != 0 {
		return nil
	}
	var out []string
	parts := strings.Split(cmd, `"`)
	for i, part := range parts {
		if i%2 == 1 {
			out = append(out, part)
		} else if i > 0 && part != "" && part[0] != ' ' || i < len(parts)-1 && part != "" && part[len(part)-1] != ' ' {
			return nil // a quote inside a word
		} else {
			out = append(out, strings.Fields(part)...)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// GoQA returns the admitted Go operation. Only test can satisfy the test requirement.
func GoQA(cmd string) string {
	w := Words(cmd)
	if len(w) < 2 || w[0] != "go" || w[1] != "test" && w[1] != "vet" {
		return ""
	}
	for _, a := range w[2:] {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		flag, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch flag {
		case "c", "o", "exec", "toolexec", "vettool":
			return ""
		}
	}
	return w[1]
}
