package main

import "testing"

func TestCargoTestDoesNotDiscardValuesOnSwitches(t *testing.T) {
	for _, flag := range []string{"--lib=no", "--release=no", "--locked=no", "--no-fail-fast=no"} {
		t.Run(flag, func(t *testing.T) {
			if _, ok := parseCargoTest("cargo test " + flag); ok {
				t.Errorf("accepted %q by treating it as a bare switch; Cargo rejects a value on this option", flag)
			}
		})
	}
	if c, ok := parseCargoTest("cargo test --release --lib --features=one --test=integration"); !ok ||
		c.selection() != "--release --features one" || c.missingNamedTarget([]testExe{{Kind: "test", Name: "integration"}}) != -1 {
		t.Fatal("valid bare switches and joined option values must still parse")
	}
}
