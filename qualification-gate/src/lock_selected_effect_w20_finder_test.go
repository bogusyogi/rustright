package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLockSuccessRequiresTheSelectedCargoLock(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := copyFile(exe, filepath.Join(bin, "cargo"+exeSuffix)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GATE_HOME", t.TempDir())
	for _, state := range []string{"creates selected lock", "keeps selected lock", "updates symlink to a regular lock", "creates virtual root lock", "writes another lock", "writes nothing", "nonregular selected lock"} {
		t.Run(state, func(t *testing.T) {
			repo := t.TempDir()
			dir := filepath.Join(repo, "crate")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := "[package]\nname = \"fixture\"\n"
			if state == "creates virtual root lock" {
				manifest = "[workspace]\nmembers = [\"member\"]\n"
				member := filepath.Join(dir, "member")
				if err := os.MkdirAll(filepath.Join(member, "src"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(member, "Cargo.toml"), []byte("[package]\nname = \"member\"\nversion = \"0.1.0\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(member, "src", "lib.rs"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "Cargo.toml"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dir, "Cargo.lock")
			trace := filepath.Join(repo, "command-calls")
			other := filepath.Join(repo, "Cargo.lock")
			env := Env{"FINDER_LOCK_RESULT_TRACE": trace, "SystemRoot": os.Getenv("SystemRoot")}
			switch state {
			case "creates selected lock", "creates virtual root lock":
				env["FINDER_LOCK_OUTPUT"] = target
			case "keeps selected lock":
				if err := os.WriteFile(target, []byte("unchanged lock"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "updates symlink to a regular lock":
				if err := os.WriteFile(other, []byte("previous lock"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, target); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("file symlink creation unavailable: %v", err)
					}
					t.Fatal(err)
				}
				env["FINDER_LOCK_OUTPUT"] = target
			case "writes another lock":
				env["FINDER_LOCK_OUTPUT"] = other
			case "nonregular selected lock":
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
				env["FINDER_LOCK_OUTPUT"] = other
			}
			pair := []*Workspace{{ID: "crate", Dir: "crate", Kind: "cargo"}, {ID: "alias", Dir: "crate", Kind: "cargo"}}
			deadline := now() + 20
			reply, code := forEach(repo, "HEAD", "lock", pair, M{"status": "pass"}, deadline, func(ws *Workspace, _ string) (M, int) {
				return lockWorkspace(repo, "fixture", newID(), ws, env, true, deadline)
			})
			rows := objs(reply["workspaces"])
			calls := strings.Fields(readText(trace))
			if state == "nonregular selected lock" {
				if code != exitFailed || len(rows) != 2 || str(rows[0], "status") != "fail" || str(rows[1], "status") != "fail" ||
					!strings.Contains(str(rows[0], "tail"), "regular Cargo.lock") || exists(trace) || exists(other) || !isDir(target) {
					t.Fatalf("present nonregular lock must be refused before Cargo starts or touches any path: exit=%d reply=%v calls=%v", code, reply, calls)
				}
				return
			}
			if state != "writes another lock" && state != "writes nothing" {
				wantChanged := state != "keeps selected lock"
				if code != exitOK || len(rows) != 2 || str(rows[0], "status") != "pass" ||
					rows[0]["changed"] != wantChanged || str(rows[1], "status") != "skipped" || len(calls) != 1 {
					t.Fatalf("selected result must prove one %s and skip its identical alias: exit=%d reply=%v calls=%v", state, code, reply, calls)
				}
				if wantChanged && readText(target) != "synthetic regular lock" {
					t.Fatal("the selected lock must contain the synthetic Cargo output")
				}
				if state == "updates symlink to a regular lock" {
					link, err := os.Readlink(target)
					if err != nil || calls[0] != "update" || readText(other) != "synthetic regular lock" {
						t.Fatalf("existing regular linked target must be refreshed, not regenerated: link=%q calls=%v error=%v", link, calls, err)
					}
				}
				return
			}
			if state == "writes another lock" && readText(other) != "synthetic regular lock" {
				t.Fatal("fixture must witness the real wrong-root effect")
			}
			if code != exitFailed || len(rows) != 2 || str(rows[0], "status") != "fail" ||
				str(rows[1], "status") != "fail" || len(calls) != 2 {
				t.Fatalf("exit 0 without the selected lock must never put a pass into dedup: exit=%d reply=%v calls=%v", code, reply, calls)
			}
		})
	}
}
