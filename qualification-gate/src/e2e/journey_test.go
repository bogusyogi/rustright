package e2e_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Adrian, 22 December 2026: "why can't 1 programme that's opened test multiple things in 1 go?" A journey is one project used the way an
// agent uses it: files are edited on disk and Gate is asked again. A step that fails is reported, and the journey carries on.
// testdata/failures.csv maps every failure on the list to the journey and step that guards it.
type journey struct {
	*envBox
	whole *testing.T
	boxes []*envBox
}

func newJourney(t *testing.T) *journey {
	t.Helper()
	b := newBox(t)
	b.write("src.txt", t.Name()+"\n") // the default input named by space
	return &journey{envBox: b, whole: t, boxes: []*envBox{b}}
}

// step runs one step. What it did to the environment and to the program under test ends with it, and the ledger begins empty.
func (j *journey) step(name string, does func(t *testing.T)) {
	j.whole.Run(name, func(t *testing.T) {
		env, bin := maps.Clone(j.env), j.bin
		for _, b := range j.boxes {
			b.t = t
		}
		_ = os.WriteFile(j.ledger, nil, 0o644)
		defer func() {
			for _, b := range j.boxes {
				b.t, b.env, b.bin = j.whole, env, bin
			}
		}()
		does(t)
	})
}

// project is another repository on this machine: the same Gate home, the same ledger, a folder of its own.
func (j *journey) project(name string) *envBox {
	b := &envBox{t: j.t, tmp: j.tmp, home: j.home, cargoHome: j.cargoHome, repo: filepath.Join(j.tmp, name), ledger: j.ledger, bin: j.bin, env: j.env}
	if err := os.MkdirAll(b.repo, 0o755); err != nil {
		j.t.Fatal(err)
	}
	b.initRepo()
	j.boxes = append(j.boxes, b)
	return b
}

// clear empties the folder and leaves one file no other step has had, so that nothing an earlier step stored answers for this one.
func (b *envBox) clear() {
	b.t.Helper()
	entries, _ := os.ReadDir(b.repo)
	for _, entry := range entries {
		if entry.Name() != ".git" {
			if err := os.RemoveAll(filepath.Join(b.repo, entry.Name())); err != nil {
				b.t.Fatal(err)
			}
		}
	}
	b.write("src.txt", b.t.Name()+"\n")
}

// plan writes the step list on disk, and lays the Rust beside it out as the standard says. Nothing is committed.
func (b *envBox) plan(cfg any) {
	b.t.Helper()
	b.writeConfig(cfg)
	b.meetStandard()
}

// ask runs a command with --json, and ends the step when it does not exit as expected.
func (b *envBox) ask(want int, args ...string) map[string]any {
	b.t.Helper()
	if args[0] != "stored" { // which answers in JSON only
		args = append(args, "--json")
	}
	code, doc := gateJSON(b.t, b, args...)
	if code != want {
		raw, _ := json.MarshalIndent(doc, "", " ")
		for _, row := range checkRows(doc) {
			if row["status"] == "fail" {
				raw = append([]byte(fmt.Sprintf("%v: %s\n", row["id"], readOr(fmt.Sprint(row["log"])))), raw...)
			}
		}
		b.t.Fatalf("gate %v: exit %d, want %d\n%s", args, code, want, raw)
	}
	return doc
}

// say runs a command, ends the step when it does not exit as expected, and gives everything it printed.
func (b *envBox) say(want int, args ...string) string {
	b.t.Helper()
	code, out, errOut := b.gate(args...)
	if code != want {
		b.t.Fatalf("gate %v: exit %d, want %d\n%s%s", args, code, want, out, errOut)
	}
	return out + errOut
}

// each asks commands that change nothing, some at a time, and judges every one.
func (b *envBox) each(asked [][]string, judge func(args []string, code int, said string)) {
	b.t.Helper()
	var all sync.WaitGroup
	var one sync.Mutex
	places := make(chan struct{}, 6)
	for _, args := range asked {
		args := args
		all.Add(1)
		go func() {
			defer all.Done()
			places <- struct{}{}
			code, out, errOut := b.gate(args...)
			<-places
			one.Lock()
			defer one.Unlock()
			judge(args, code, out+errOut)
		}()
	}
	all.Wait()
}

func contains(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not say %q:\n%s", what, want, text)
		}
	}
}

// at walks a JSON answer: a string is a key, a number a place in a list.
func at(doc any, path ...any) any {
	for _, key := range path {
		switch k := key.(type) {
		case string:
			m, _ := doc.(map[string]any)
			doc = m[k]
		case int:
			list, _ := doc.([]any)
			if k >= len(list) {
				return nil
			}
			doc = list[k]
		}
	}
	return doc
}

// resultsOf is the folder of the stage results of the files an answer is about.
func (b *envBox) resultsOf(doc map[string]any) string {
	b.t.Helper()
	tree, _ := doc["tree"].(string)
	if tree == "" {
		b.t.Fatalf("an answer that names no files: %v", doc)
	}
	return filepath.Join(b.home, "results", stageKey(b.t, b), tree)
}

// ran is the build steps of a workspace that ran: a reused one has no seconds.
func ran(doc map[string]any, ws string) (names []string) {
	steps, _ := at(doc, "build", "workspaces", ws, "steps").([]any)
	for _, s := range steps {
		if step := s.(map[string]any); step["seconds"] != nil {
			names = append(names, step["name"].(string))
		}
	}
	return names
}

// noted is the names the test's own steps wrote in the ledger, in order.
func (b *envBox) noted() string {
	var names []string
	for _, ev := range b.ledgerEvents("") {
		for _, key := range []string{"name", "label"} {
			if name, _ := ev[key].(string); name != "" {
				names = append(names, name)
			}
		}
	}
	return strings.Join(names, ",")
}

func (b *envBox) note(name string) string { return stepCmd("check", b.ledger, name) }

func space(id string, more map[string]any) map[string]any {
	ws := map[string]any{"id": id, "dir": ".", "reads": []string{"src.txt"}}
	maps.Copy(ws, more)
	return ws
}

func planOf(checks []map[string]any, spaces ...map[string]any) map[string]any {
	cfg := map[string]any{}
	if checks != nil {
		cfg["checks"] = checks
	}
	if spaces != nil {
		cfg["workspaces"] = spaces
	}
	return cfg
}

func check(id, cmd string, more ...any) map[string]any {
	row := map[string]any{"id": id, "cmd": cmd}
	for i := 0; i+1 < len(more); i += 2 {
		row[more[i].(string)] = more[i+1]
	}
	return row
}

func makes(cmd string, outputs ...string) map[string]any {
	return map[string]any{"cmd": cmd, "outputs": outputs}
}
