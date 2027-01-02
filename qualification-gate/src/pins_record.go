package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"gate/internal/discover"
)

// G45. A partial observation must never advance the full record timestamp.
func (u *pinPlan) registryRecord() error {
	text, err := u.disk(publishedRecord)
	if err != nil {
		return err
	}
	var doc struct {
		Schema      int
		Registry    map[string]map[string]string
		RefreshedAt time.Time
	}
	if json.Unmarshal([]byte(text), &doc) != nil || doc.Schema != 3 || doc.Registry["cargo"] == nil || doc.Registry["npm"] == nil {
		return fmt.Errorf("G45: invalid registry record")
	}
	if time.Since(doc.RefreshedAt) <= 6*time.Hour {
		return nil
	}
	// G45 only concerns edits to crates at potentially unpublished versions.
	edits, err := gitRunUntil(u.run.repo, nil, "", u.deadline, "diff", "--name-only", "origin/main..."+u.run.sha, "--", "crates")
	if err != nil || edits == "" {
		return nil
	} // repository preflight owns the actual push range
	changed := map[string]bool{}
	for file := range strings.SplitSeq(edits, "\n") {
		parts := strings.Split(file, "/")
		if len(parts) >= 3 {
			changed[parts[1]] = true
		}
	}
	names := map[string]map[string]bool{"cargo": {}, "npm": {}}
	for kind, rows := range doc.Registry {
		if names[kind] == nil {
			return fmt.Errorf("G45: unsupported registry")
		}
		for name := range rows {
			names[kind][name] = true
		}
	}
	needed := false
	for f := range u.files {
		parts := strings.Split(f, "/")
		if len(parts) != 3 {
			continue
		}
		if parts[0] == "crates" && parts[2] == "Cargo.toml" {
			raw, e := u.disk(f)
			if e != nil {
				return e
			}
			tree, e := discover.ParseTOML(raw)
			if e != nil {
				return fmt.Errorf("G45: invalid %s", f)
			}
			pkg, _ := tree["package"].(map[string]any)
			n, _ := pkg["name"].(string)
			v, _ := pkg["version"].(string)
			if n != "" {
				names["cargo"][n] = true
				if changed[parts[1]] && pkg["publish"] != false && v != "" && v != doc.Registry["cargo"][n] {
					needed = true
				}
			}
		}
		if parts[0] == "packages" && parts[2] == "package.json" {
			raw, e := u.disk(f)
			if e != nil {
				return e
			}
			var pkg struct {
				Name    string
				Private bool
			}
			if json.Unmarshal([]byte(raw), &pkg) != nil {
				return fmt.Errorf("G45: invalid %s", f)
			}
			if !pkg.Private && pkg.Name != "" {
				names["npm"][pkg.Name] = true
			}
		}
	}
	if !needed {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), min(90*time.Second, time.Duration((u.deadline-now())*1e9)))
	defer cancel()
	type item struct{ k, n, v, why string }
	tasks := make(chan item, len(names["cargo"])+len(names["npm"]))
	results := make(chan item, cap(tasks))
	for k, m := range names {
		for n := range m {
			if (k == "cargo" && !publicCrate.MatchString(n)) || (k == "npm" && !publicNPM.MatchString(n)) {
				return fmt.Errorf("G45: unsupported registry owner %s", n)
			}
			tasks <- item{k: k, n: n}
		}
	}
	close(tasks)
	var workers sync.WaitGroup
	for range 12 {
		workers.Go(func() {
			for t := range tasks {
				if ctx.Err() != nil || stopping.Load() {
					return
				}
				p := pin{name: t.n, kind: either(t.k == "cargo", "crate", "npm")}
				answer := askRegistry(ctx, p)
				t.why = answer.why
				t.v = answer.latest
				if t.k == "cargo" {
					for _, v := range answer.offered {
						if !answer.withdrawn[v] && !strings.Contains(strings.SplitN(v, "+", 2)[0], "-") && verOrder(v, t.v) > 0 {
							t.v = v
						}
					}
				}
				results <- t
			}
		})
	}
	workers.Wait()
	close(results)
	if len(results) != cap(tasks) {
		return fmt.Errorf("G45: registry refresh incomplete (%d/%d)", len(results), cap(tasks))
	}
	original, _ := json.MarshalIndent(doc.Registry, "", "  ")
	for t := range results {
		if t.why == "registry entry absent" && doc.Registry[t.k][t.n] == "" {
			continue
		}
		if t.why != "" {
			return fmt.Errorf("G45: %s: %s", t.n, t.why)
		}
		if t.v != "" {
			doc.Registry[t.k][t.n] = t.v
		}
	}
	updated, _ := json.MarshalIndent(doc.Registry, "", "  ")
	// Keep unrelated ordering, legacy sections and whitespace unchanged.
	indent := func(b []byte) string { return strings.ReplaceAll(string(b), "\n", "\n  ") }
	raw := normalLF(text)
	if strings.Count(raw, indent(original)) != 1 {
		return fmt.Errorf("G45: noncanonical registry block")
	}
	raw = strings.Replace(raw, indent(original), indent(updated), 1)
	var header struct{ RefreshedAt string }
	if json.Unmarshal([]byte(raw), &header) != nil || header.RefreshedAt == "" || strings.Count(raw, header.RefreshedAt) != 1 {
		return fmt.Errorf("G45: ambiguous date")
	}
	return u.propose(publishedRecord, strings.Replace(raw, header.RefreshedAt, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), 1))
}
