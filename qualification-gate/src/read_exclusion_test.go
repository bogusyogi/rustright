package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestOneDirectoryExclusionTracksTheSelectedTree(t *testing.T) {
	read := func(value string) (*Config, error) {
		return parseConfig(fmt.Sprintf(`{"checks":[{"id":"catalogue","cmd":"echo checked","reads":["crates",%q]}]}`, value), "checks")
	}
	cfg, err := read("!crates/*/src")
	if err != nil {
		t.Fatal(err)
	}
	r := newRepo(t)
	r.write("crates/a/Cargo.toml", "a")
	r.write("crates/a/src/lib.rs", "first")
	original := r.commit()
	key := func(sha string) string {
		t.Helper()
		checks, err := planChecks(r.dir, sha, cfg, nil, false)
		if err != nil || len(checks) != 1 {
			t.Fatalf("plan: %v, %v", checks, err)
		}
		return checks[0].key
	}
	baseline := key(original)
	previous := baseline
	change := func(file string, ignored bool) {
		t.Helper()
		r.write(file, "edited: "+file)
		current := key(r.commit())
		if (previous == current) != ignored {
			t.Errorf("%s: reused %t, want %t", file, current == previous, ignored)
		}
		previous = current
	}
	for _, file := range []string{
		"crates/a/src/lib.rs",
		"crates/new/src/sub/mod.rs",
		"crates/new with spaces/src/nested/file.rs",
	} {
		change(file, true)
	}
	for _, file := range []string{
		"crates/new/Cargo.toml",
		"crates/a/Cargo.toml",
		"crates/new/Cargo.lock",
		"crates/src/lib.rs",
		"crates/new/sub/src/lib.rs",
		"crates/a/src-more/lib.rs",
		"crates/third/src",
		"crates/a/catalog/ownership.json",
	} {
		change(file, false)
	}
	if key(original) != baseline {
		t.Fatal("selected revision ignored")
	}
	for _, bad := range []string{"crates/*/src", "!crates/*.json", "!crates/**/src", "!crates/a*/src", "!crates/*/*/src", "!crates/*/s?c", "!crates/*/src*", "!crates/*", "!crates/../*/src", "!other/*/src", "!crates/*/../src"} {
		if _, err := read(bad); err == nil || !strings.Contains(err.Error(), "reads") {
			t.Errorf("accepted or misreported %q: %v", bad, err)
		}
	}
}
