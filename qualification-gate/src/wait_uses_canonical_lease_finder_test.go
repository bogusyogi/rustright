package main

import "testing"

// L113/L179: the same accepted run is addressed by ID or workspace alias.
// Even an already recorded result is not an answer while that run holds
// its native lease. No fixture subprocess is started or signalled.
func TestWaitChecksCanonicalLeaseForAnAlias(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id, alias = "run-with-terminal-receipt", "workspace-alias"
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "pass", "status": "pass", "exit_code": exitOK}); err != nil {
		t.Fatal(err)
	}
	if err := writeBytes(p("jobs", alias, "run"), []byte(id+"\n")); err != nil {
		t.Fatal(err)
	}
	lease := &OsLock{path: detachLock(id)}
	if !lease.acquire() {
		t.Fatal("could not obtain fixture run lease")
	}
	t.Cleanup(lease.release)
	for _, requested := range []string{id, alias} {
		if code := cmdWait([]string{requested, "--timeout", "1"}); code != exitTimeout {
			t.Errorf("wait %q returned %d while canonical lease was held; want %d", requested, code, exitTimeout)
		}
	}
	lease.release()
	for _, requested := range []string{id, alias} {
		if code := cmdWait([]string{requested, "--timeout", "1"}); code != exitOK {
			t.Errorf("wait %q returned %d after canonical lease was released; want %d", requested, code, exitOK)
		}
	}
}

func TestWaitKeepsOneHopAliasProvenance(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const alias, target, other = "initial-alias", "chosen-run", "wrong-second-hop"
	for label, id := range map[string]string{alias: target, target: other} {
		if err := writeBytes(p("jobs", label, "run"), []byte(id+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSON(detachFile(target), M{"run_id": target, "state": "pass", "status": "pass", "exit_code": exitOK}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(detachFile(other), M{"run_id": other, "state": "fail", "status": "fail", "exit_code": exitFailed}); err != nil {
		t.Fatal(err)
	}
	chosen, unrelated := readText(detachFile(target)), readText(detachFile(other))
	if code := cmdWait([]string{alias, "--timeout", "1"}); code != exitOK {
		t.Fatalf("wait followed past the first selected run: exit=%d", code)
	}
	if readText(detachFile(target)) != chosen || readText(detachFile(other)) != unrelated {
		t.Fatal("wait mutated a selected or unrelated terminal result")
	}
}
