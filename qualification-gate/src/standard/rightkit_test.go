package main

import (
	"strings"
	"testing"
)

func TestInterimMainPush(t *testing.T) {
	files := map[string]bool{"package.json": true, rkContract: true}
	data := map[string]string{"package.json": `{"name":"rightkit-shared"}`, rkContract: "| GC-T25 | a push starts only the cheap rows on `main` (G17) | operative | - |"}
	read := func(p string) string { return data[p] }
	allowed := func(digest string) bool { return interimMainPush(rkWorkflow, "main", digest, files, read) }
	if !allowed(rkWorkflowSHA) {
		t.Fatal("reviewed main push refused")
	}
	if allowed(reviewedHash("on: push")) {
		t.Fatal("unreviewed workflow allowed")
	}
	if interimMainPush("other.yml", "main", rkWorkflowSHA, files, read) || interimMainPush(rkWorkflow, "dev", rkWorkflowSHA, files, read) {
		t.Fatal("wrong workflow or ref")
	}
	files[rkContract] = false
	if allowed(rkWorkflowSHA) {
		t.Fatal("untracked contract")
	}
	files[rkContract] = true
	data["package.json"] = `{"name":"other"}`
	if allowed(rkWorkflowSHA) {
		t.Fatal("other repository")
	}
	data["package.json"] = `{"name":"rightkit-shared"}`
	data[rkContract] = strings.Replace(data[rkContract], "operative", "retired", 1)
	if allowed(rkWorkflowSHA) {
		t.Fatal("retired GC-T25")
	}
}

func TestG35HostIdentity(t *testing.T) {
	files := map[string]bool{"package.json": true, rkReviews: true}
	record := `{"file":"` + rkBuild + `","sha256":"` + rkBuildSHA + `","kinds":["git"],"reason":"host only"}`
	ledger := func(r string) string { return `{"exceptions":[` + r + `]}` }
	data := map[string]string{"package.json": `{"name":"rightkit-shared"}`, rkReviews: ledger(record)}
	read := func(p string) string { return data[p] }
	allowed := func(hash string) bool { return reviewedHostIdentity(rkBuild, hash, files, read) }
	if !allowed(rkBuildSHA) {
		t.Fatal("reviewed G35 record refused")
	}
	if reviewedHostIdentity("other/build.rs", rkBuildSHA, files, read) {
		t.Fatal("wrong path")
	}
	edited := reviewedHash("git rev-parse HEAD")
	data[rkReviews] = ledger(strings.Replace(record, rkBuildSHA, edited, 1))
	if allowed(edited) {
		t.Fatal("self-approved hash allowed")
	}
	for _, bad := range []string{"{", ledger(""), ledger(record + "," + record), ledger(strings.Replace(record, rkBuildSHA, edited, 1)), ledger(strings.Replace(record, "host only", " ", 1)), ledger(strings.Replace(record, "git", "path", 1))} {
		data[rkReviews] = bad
		if allowed(rkBuildSHA) {
			t.Fatalf("invalid G35 review %s", bad)
		}
	}
	data[rkReviews] = ledger(record)
	files[rkReviews] = false
	if allowed(rkBuildSHA) {
		t.Fatal("untracked ledger")
	}
	files[rkReviews] = true
	data["package.json"] = `{"name":"other"}`
	if allowed(rkBuildSHA) {
		t.Fatal("other repository")
	}
}
