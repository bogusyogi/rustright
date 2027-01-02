package main

import (
	"context"
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const publishedRecord = "ci/published-versions.json"
const ownershipCatalog = "crates/rightkit-ownership/catalog/ownership-catalog.json"

var catalogCopies = map[string]string{
	"packages/build-control-policy/src/ownership-fingerprints.json":     ownershipCatalog,
	"packages/build-control-policy/src/ownership-session-catalog.json":  ownershipCatalog,
	"packages/build-control-policy/src/ownership-session-versions.json": publishedRecord,
	"crates/rightkit-ownership/src/ownership-repositories.json":         "packages/build-control-policy/src/ownership-repositories.json",
}

func repairReason(file string) string {
	if catalogCopies[file] != "" {
		return "G38"
	}
	switch file {
	case publishedRecord:
		return "G45"
	case "INDEX.md", "docs/CAPABILITY-MAP.md", "docs/PORT-MATRIX.md", "docs/port-matrix.html":
		return "G10"
	case ".gitattributes":
		return "G25"
	}
	if strings.HasSuffix(file, ".go") {
		return "gofmt"
	}
	return ""
}

func (r *stageRun) producerRepair() bool {
	for _, check := range r.cfg.Checks {
		if check.ID == "repository-preflight" && check.Cmd == "node scripts/ci/gate-preflight.mjs" {
			origin, err := gitLine(r.repo, "remote", "get-url", "origin")
			slug := githubSlug.FindStringSubmatch(origin)
			return err == nil && len(slug) == 2 && (strings.EqualFold(slug[1], "bogusyogi/rightkit") || strings.EqualFold(slug[1], "Orthic-Labs/rightkit"))
		}
	}
	return false
}
func (r *stageRun) hasMechanical() bool {
	for _, check := range r.cfg.Checks {
		if check.Cmd == "gofmt -l ." && len(check.Skips) == 0 {
			return true
		}
	}
	return r.producerRepair()
}

func (u *pinPlan) propose(file, text string) error {
	if !u.files[file] {
		return fmt.Errorf("repair needs tracked %s", file)
	}
	old, err := u.disk(file)
	if err != nil {
		return err
	}
	if normalLF(old) != normalLF(text) {
		u.after[file] = text
	}
	return nil
}
func (u *pinPlan) mechanical() error {
	for _, check := range u.run.cfg.Checks {
		if check.Cmd != "gofmt -l ." || len(check.Skips) > 0 {
			continue
		}
		for _, read := range check.Reads {
			file := path.Join(check.Dir, read)
			if !u.files[file] || !strings.HasSuffix(file, ".go") || strings.Contains("/"+file, "/vendor/") {
				continue
			}
			text, err := u.disk(file)
			if err != nil {
				return err
			}
			if strings.Contains(text, "// Code generated ") {
				continue
			}
			formatted, err := format.Source([]byte(text))
			if err != nil {
				return fmt.Errorf("gofmt %s: %w", file, err)
			}
			if err = u.propose(file, string(formatted)); err != nil {
				return err
			}
		}
	}
	if !u.run.producerRepair() {
		return nil
	}
	attrs, err := u.disk(".gitattributes")
	if err != nil {
		return err
	}
	if !strings.Contains("\n"+normalLF(attrs)+"\n", "\n* text=auto eol=lf\n") {
		for line := range strings.SplitSeq(attrs, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "* ") {
				return fmt.Errorf("G25: conflicting default in .gitattributes")
			}
		}
		if err = u.propose(".gitattributes", "* text=auto eol=lf\n"+attrs); err != nil {
			return err
		}
	}
	if err = u.registryRecord(); err != nil {
		return err
	}
	for copy, source := range catalogCopies {
		text, err := u.disk(source)
		if err != nil {
			return err
		}
		if edited, ok := u.after[source]; ok {
			text = edited
		}
		if !json.Valid([]byte(text)) {
			return fmt.Errorf("G38: invalid %s", source)
		}
		if source != publishedRecord {
			original, e := gitRunUntil(u.run.repo, nil, "", u.deadline, "show", "HEAD:"+source)
			if e != nil || normalLF(original) != normalLF(text) {
				return fmt.Errorf("G38: changed ownership input %s requires review", source)
			}
		}
		if err = u.propose(copy, text); err != nil {
			return err
		}
	}
	return u.renderLocal()
}

// Only reviewed renderer modules run. Their inputs are copied into an isolated
// directory without node_modules, hooks, app repositories or write permission.
var renderModules = map[string]string{
	"scripts/generate-index.mjs":                                   "6abb32c28ea7e63e4cb7b8bedb4ad3906d026a3655e641493a8f91c6c6f5a472",
	"scripts/generate-port-matrix.mjs":                             "3097939cc366acb499d5bc3d5d3d82a36a85ad97b8df3adaca427c485c1b3122",
	"scripts/ownership/declarations.mjs":                           "46bcc49197e7347e043f73de3ab23d1e7b51e5d33822f4a4ca2a7900da426938",
	"packages/build-control-policy/src/ownership-availability.mjs": "933823f775b0e753e7ffed07d26ef33c17cdf4d5972885890c7160604b93dea5",
}

const renderScript = `
import {readFileSync} from 'node:fs'
import {generateLocal} from './scripts/generate-index.mjs'
import {renderPortMatrix} from './scripts/generate-port-matrix.mjs'
const model=JSON.parse(readFileSync('docs/port-matrix.json','utf8'))
if(model.schema!==1||!Array.isArray(model.apps)||!Array.isArray(model.packages))throw Error('invalid port matrix')
const out={...generateLocal({root:process.cwd()}),...renderPortMatrix(model)}
delete out['docs/port-matrix.json']
process.stdout.write(JSON.stringify(out))
`

func (u *pinPlan) renderLocal() error {
	root, err := os.MkdirTemp("", "gate-render-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	for file := range u.files {
		parts := strings.Split(file, "/")
		data := len(parts) == 3 && (parts[0] == "packages" || parts[0] == "crates") && (parts[2] == "Cargo.toml" || parts[2] == "package.json" || parts[2] == "README.md")
		hash := renderModules[file]
		if !data && hash == "" && file != ownershipCatalog && file != publishedRecord && file != "docs/port-matrix.json" {
			continue
		}
		text, err := u.disk(file)
		if err != nil {
			return err
		}
		if edited, ok := u.after[file]; ok {
			text = edited
		}
		if hash != "" && sha256Hex([]byte(normalLF(text))) != hash {
			return fmt.Errorf("G10: review changed renderer %s before regeneration", file)
		}
		dest := filepath.Join(root, filepath.FromSlash(file))
		if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		if err = os.WriteFile(dest, []byte(text), 0600); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), min(15*time.Second, time.Duration((u.deadline-now())*1e9)))
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "--permission", "--allow-fs-read="+root, "--input-type=module", "-e", renderScript)
	cmd.Dir = root
	quiet(cmd)
	noConsole(cmd)
	cmd.Env = []string{"SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("G10: local renderer failed: %w", err)
	}
	var docs map[string]string
	if json.Unmarshal(out, &docs) != nil || len(docs) != 4 {
		return fmt.Errorf("G10: incomplete renderer result")
	}
	for file, text := range docs {
		if repairReason(file) != "G10" || text == "" {
			return fmt.Errorf("G10: invalid renderer result")
		}
		if err = u.propose(file, text); err != nil {
			return err
		}
	}
	return nil
}
