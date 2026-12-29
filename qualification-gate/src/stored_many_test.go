package main

import "testing"

func TestStoredManySelectors(t *testing.T) {
	cfg := &Config{Workspaces: []Workspace{{ID: "alpha"}, {ID: "beta"}}}
	for _, ids := range [][]string{nil, {"alpha"}, {"beta", "alpha"}} {
		if err := storedSelectors(cfg, ids); err != nil {
			t.Fatal(err)
		}
	}
	for _, ids := range [][]string{{" "}, {"alpha", "alpha"}, {"unknown", "beta"}} {
		if storedSelectors(cfg, ids) == nil {
			t.Errorf("accepted %q", ids)
		}
	}
}

func TestStoredManyAggregate(t *testing.T) {
	verify := func(id string) (M, int) {
		return M{"status": "pass", "class_a": "pass", "build_status": "fail", "tests_status": either(id == "tested", "pass", "not-required"), "workspaces": M{id: M{"build_status": "pass"}}}, exitOK
	}
	out := M{"to": "build", "test_digest": "linked"}
	if rc := combineStored(out, []string{"tested", "empty"}, verify); rc != 0 || out["build_status"] != "pass" || out["tests_status"] != "pass" {
		t.Fatal(rc, out)
	}
	if rc := combineStored(out, []string{"empty", "other"}, verify); rc != 0 || out["tests_status"] != "not-required" {
		t.Fatal(rc, out)
	}
	if rc := combineStored(out, []string{"empty", "missing"}, func(id string) (M, int) {
		if id == "missing" {
			return nil, exitUsage
		}
		return verify(id)
	}); rc != exitUsage || out["status"] != "not-stored" || resultWorkspace(out, "missing") == nil {
		t.Fatal(rc, out)
	}
}
