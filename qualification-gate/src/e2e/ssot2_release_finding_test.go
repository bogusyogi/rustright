//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// L187: a package step that leaves no archive must not be credited with the archive an earlier run left in the build
// folder. The stale file sits where the declared output is looked for; the gate must say the output is missing.
func TestL187APackageStepThatMakesNoArchiveIsNotCreditedWithAStaleOneFromAnEarlierRun(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "one\n")
	cfg := func(pack string) map[string]any {
		return map[string]any{
			"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws/src.txt"},
				"b":       []map[string]any{{"cmd": stepCmd("step", b.ledger, "ws-b", "src.txt"), "reads": []string{"ws/src.txt"}}},
				"package": []map[string]any{{"cmd": pack, "outputs": []string{"ws-pack.out"}, "reads": []string{"ws/src.txt"}}}}},
		}
	}
	b.writeConfig(cfg(stepCmd("step", b.ledger, "ws-pack", "src.txt")))
	b.commit("makes the archive")
	b.startServices()
	t.Cleanup(b.stopServices)
	_, reply := b.runJSON("package", "--workspace", "ws")
	wcode, results := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("good control, the package that makes its archive: %d %v", wcode, results)
	}
	good := stepNamed(results[0], "package:1")
	if good["status"] != "pass" {
		t.Fatalf("good control: %v", good)
	}
	firstDigest := fmt.Sprint(good["sha256"].(map[string]any)["ws-pack.out"])
	// The packager is now a program that succeeds and writes nothing; the earlier archive is still in the build folder.
	b.writeConfig(cfg(stepCmd("pass")))
	b.commit("packager no longer makes the archive")
	_, reply = b.runJSON("package", "--workspace", "ws")
	wcode, results = b.waitJobs(reply)
	bad := stepNamed(results[0], "package:1")
	if sums, ok := bad["sha256"].(map[string]any); ok && fmt.Sprint(sums["ws-pack.out"]) == firstDigest {
		t.Logf("the stored digest %s is the earlier run's archive", firstDigest)
	}
	if wcode == 0 || bad["status"] != "fail" || !strings.Contains(fmt.Sprint(bad["tail"]), "declared output is missing: ws-pack.out") {
		t.Fatalf("the stale archive was credited to a step that made none: %d %v", wcode, bad)
	}
}
