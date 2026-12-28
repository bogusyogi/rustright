package main

import (
	"os"
	"testing"
)

// Use the real argv dispatcher and --json preflight renderer but no native
// preflight command, process, or signal. An unacknowledged final receipt must
// not be presented as a passing final response.
func TestForegroundJSONDoesNotClaimPassAfterFinalReceiptFault(t *testing.T) {
	for _, broken := range []bool{true, false} {
		t.Run(either(broken, "blocked terminal write", "ordinary final write"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, verb = "fixture-foreground-json-final", "fixture-preflight-json-final"
			at := detachFile(id)
			if broken {
				if err := os.MkdirAll(at, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			saved := held
			t.Cleanup(func() { held = saved; delete(routes, verb) })
			routes[verb] = func(args []string) int {
				a, err := parseArgs(args, nil, []string{"json"})
				if err != nil || !a.flag["json"] {
					t.Fatalf("argv did not reach the actual --json renderer: %v", err)
				}
				held = &folderHold{known: true, rec: M{"run_id": id}}
				return (&stageRun{preflight: M{"status": "pass"}}).reportPreflight(a)
			}
			out, err := os.CreateTemp(t.TempDir(), "stdout")
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			before := os.Stdout
			code := func() int {
				os.Stdout = out
				defer func() { os.Stdout = before }()
				return cliMain([]string{verb, "--json"})
			}()
			if err := out.Close(); err != nil {
				t.Fatal(err)
			}
			reply := readJSON(out.Name())
			if broken {
				if code != exitDown || (reply["status"] != "refused" && reply["status"] != "unreadable") || (str(reply, "reason") == "" && str(reply, "error") == "") {
					t.Fatalf("pass-looking JSON or successful exit after failed final write: exit=%d JSON=%v", code, reply)
				}
			} else if code != exitOK || reply["status"] != "pass" || readJSON(at)["state"] != "pass" {
				t.Fatalf("ordinary run lost its output or final proof: exit=%d JSON=%v receipt=%v", code, reply, readJSON(at))
			}
		})
	}
}
