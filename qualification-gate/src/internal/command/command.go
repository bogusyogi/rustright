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
