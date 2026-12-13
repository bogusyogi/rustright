package e2e_test

import (
	"fmt"
	"strings"
)

// The tests of this file are unit tests now (unit_g4_test.go). RR-5, from acceptance/test_fixes.py (WhatSetupLeftIsChecked, TheCopyIsTheCommit), ported 11 December 2026: a
// matching key is not proof that the files are there. What a setup step declared it leaves is looked at before
// anything is reused, also when the whole request would be reused; and the files the checks and builds see are
// the commit's.

func setupConfig(b *envBox) map[string]any {
	return map[string]any{
		"setup":  []map[string]any{{"cmd": stepCmd("setup", b.ledger, "deps", "lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"deps-installed.txt"}}},
		"checks": []map[string]any{{"id": "needs-deps", "reads": []string{"ws1"}, "cmd": stepCmd("needs", "deps-installed.txt")}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1", "lock.txt"},
			"setup": []map[string]any{{"cmd": stepCmd("setup", b.ledger, "ws", "../lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"ws-installed.txt"}}},
			"b":     []string{stepCmd("needs", "ws-installed.txt"), stepCmd("step", b.ledger, "ws1-b", "src.txt")},
		}},
	}
}

func setupsRun(b *envBox) string {
	var names []string
	for _, ev := range b.ledgerEvents("setup") {
		names = append(names, fmt.Sprint(ev["name"]))
	}
	return strings.Join(names, " ")
}
