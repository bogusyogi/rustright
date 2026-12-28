package main

import "testing"

// A live requested-run lease must be checked for overlap before another
// remote request can reach the provider. An undecodable record can't show
// that its live lease is for some other commit.
func TestRemoteClaimRefusesUnverifiableLiveLease(t *testing.T) {
	for _, tc := range []struct {
		name string
		held bool
		body string
		pass bool
	}{
		{"live verified unrelated commit", true, `{"run_id":"previous","repo_key":"repo","route":"remote","commit":"other","workspaces":[]}`, true},
		{"live exact same commit", true, `{"run_id":"previous","repo_key":"repo","route":"remote","commit":"selected","workspaces":[]}`, false},
		{"live readable claim for another repository needs no commit here", true, `{"repo_key":"other-repo"}`, true},
		{"live readable claim for another route needs no repository here", true, `{"route":"ci"}`, true},
		{"live same-scope claim with missing commit", true, `{"run_id":"previous","repo_key":"repo","route":"remote"}`, false},
		{"live claim with missing routing scope", true, `{"run_id":"previous"}`, false},
		{"live unreadable claim", true, "{", false},
		{"abandoned unreadable claim", false, "{", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			ensureHome()
			previous := &OsLock{path: p("asked", "previous.lock")}
			if tc.held {
				if !previous.acquire() {
					t.Fatal("fixture could not hold the earlier claim lease")
				}
				defer previous.release()
			}
			if err := writeBytes(p("asked", "previous.json"), []byte(tc.body)); err != nil {
				t.Fatal(err)
			}
			request := &folderHold{rec: M{"run_id": "next", "route": "remote", "commit": "selected", "folder": t.TempDir()}}
			release, err := request.claimBuild("repo", nil)
			if release != nil {
				defer release()
			}
			if (err == nil) != tc.pass || (release != nil) != tc.pass {
				t.Errorf("accepted=%v release=%v error=%v, want accepted=%v", err == nil, release != nil, err, tc.pass)
			}
		})
	}
}
