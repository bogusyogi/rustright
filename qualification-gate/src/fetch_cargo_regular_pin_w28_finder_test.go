package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A fetch of an explicit commit cannot use the later checkout's ordinary
// rustup pin even when Cargo.toml and Cargo.lock are unchanged.
func TestCargoFetchRequiresTheSelectedRegularPinBytes(t *testing.T) {
	for _, pin := range []string{"rust-toolchain", "rust-toolchain.toml", "tool/rust-toolchain.toml"} {
		t.Run(pin, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			bin, notes := t.TempDir(), t.TempDir()
			cargoCalls, pnpmCalls := filepath.Join(notes, "cargo-calls"), filepath.Join(notes, "pnpm-calls")
			writeFakeTool(t, bin, "cargo", "echo selected >> \""+cargoCalls+"\"\n", "echo selected>>\""+cargoCalls+"\"\r\n")
			writeFakeTool(t, bin, "pnpm", "echo selected >> \""+pnpmCalls+"\"\n", "echo selected>>\""+pnpmCalls+"\"\r\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			r := newRepo(t)
			r.write("tool/Cargo.toml", "[package]\nname = \"tool\"\nversion = \"0.1.0\"\n")
			r.write("tool/Cargo.lock", "version = 4\n")
			r.write("tool/src/lib.rs", "pub fn fixture() {}\n")
			r.write("web/package.json", "{}\n")
			r.write("web/pnpm-lock.yaml", "fixture lock\n")
			r.write(".gate.toml", "[workspace.tool]\ndir = \"tool\"\nb = [\"cargo build --locked\"]\n\n[workspace.web]\ndir = \"web\"\nkind = \"node\"\ntests = [\"node -e 1\"]\n")
			format := func(version string) string {
				return either(strings.HasSuffix(pin, ".toml"), "[toolchain]\nchannel = \""+version+"\"\n", version+"\n")
			}
			r.write(pin, format("1.100.1"))
			old := r.commit()
			r.write(pin, format("1.101.0"))
			current := r.commit()
			if paths := r.git("diff-tree", "-r", "--no-commit-id", "--name-only", old, current); paths != pin {
				t.Fatalf("only the regular compiler pin must differ: got %q", paths)
			}

			code, reply := captureFetchJSON(t, r.dir, "--commit", old, "--workspace", "tool")
			if code == exitOK || readText(cargoCalls) != "" || !strings.Contains(string(encodeJSON(reply)), pin) {
				t.Fatalf("different selected Rust pin must be named and refuse before native Cargo: exit=%d reply=%v calls=%q", code, reply, readText(cargoCalls))
			}

			if code, reply := captureFetchJSON(t, r.dir, "--commit", old, "--workspace", "web"); code != exitOK || strings.Count(readText(pnpmCalls), "selected") != 1 {
				t.Fatalf("the same Rust mismatch must not stop a Node-only request: exit=%d reply=%v calls=%q", code, reply, readText(pnpmCalls))
			}
			if code, reply := captureFetchJSON(t, r.dir, "--commit", current, "--workspace", "tool"); code != exitOK || strings.Count(readText(cargoCalls), "selected") != 1 {
				t.Fatalf("matching another normal selected Cargo pin must reach the offline stand-in exactly once: exit=%d reply=%v calls=%q", code, reply, readText(cargoCalls))
			}
			r.write(pin, format("1.102.0"))
			if code, reply := captureFetchJSON(t, r.dir, "--workspace", "tool"); code != exitOK || str(reply, "commit") == current || strings.Count(readText(cargoCalls), "selected") != 2 {
				t.Fatalf("default disk fetch must still authorize the changed on-disk pin: exit=%d reply=%v calls=%q", code, reply, readText(cargoCalls))
			}

			r.git("rm", "-f", "--", pin)
			r.write(".gitignore", pin+"\n")
			absent := r.commit()
			r.write(pin, format("1.103.0"))
			r.git("check-ignore", "--", pin)
			if code, reply := captureFetchJSON(t, r.dir, "--commit", absent, "--workspace", "tool"); code == exitOK || !strings.Contains(string(encodeJSON(reply)), pin) || strings.Count(readText(cargoCalls), "selected") != 2 {
				t.Fatalf("ignored pin with no selected committed bytes must refuse before invoking Cargo: exit=%d reply=%v calls=%q", code, reply, readText(cargoCalls))
			}
		})
	}
}
