package main

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// B3 catches explicit release effects in a producer command and the committed
// package scripts it names. Opaque programs still need separate effect review.
var productionEffect = regexp.MustCompile(`(?i)^(?:systemctl(?:\.exe)?\s+(?:--user\s+)?(?:restart|reload)|service\s+\S+\s+restart|(?:npx\s+)?wrangler\s+deploy|aws\s+cloudfront\s+create-invalidation|(?:npm|pnpm|yarn)(?:\.cmd)?\s+(?:publish|restart|(?:run(?:-script)?\s+)(?:deploy|restart-service|purge-cache)(?::[\w-]+)?))(?:\s|$)`)
var packageScript = regexp.MustCompile(`^(?:npm|pnpm|yarn)(?:\.cmd)?\s+run(?:-script)?\s+([\w:.-]+)(?:\s|$)`)

func buildEffect(cmd, dir string, files map[string]bool, read func(string) string) string {
	manifest := path.Join(dir, "package.json")
	var pkg struct{ Scripts map[string]string }
	seen := map[string]bool{}
	todo := []string{cmd}
	for len(todo) != 0 {
		next := todo[0]
		todo = todo[1:]
		for _, part := range strings.FieldsFunc(next, func(c rune) bool { return strings.ContainsRune("&|;\n", c) }) {
			part = strings.TrimSpace(part)
			if productionEffect.MatchString(part) {
				return part
			}
			match := packageScript.FindStringSubmatch(part)
			if match == nil || !files[manifest] || seen[match[1]] {
				continue
			}
			if len(seen) == 0 {
				_ = json.Unmarshal([]byte(read(manifest)), &pkg)
			}
			seen[match[1]] = true
			for _, prefix := range []string{"pre", "", "post"} {
				if script := pkg.Scripts[prefix+match[1]]; script != "" {
					todo = append(todo, script)
				}
			}
		}
	}
	return ""
}
