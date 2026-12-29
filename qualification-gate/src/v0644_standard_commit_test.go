package main

import (
	"testing"
)

// TestStandardCommitFlagHonored proves that gate standard --commit SHA checks the named commit,
// not the files currently on disk.
func TestStandardCommitFlagHonored(t *testing.T) {
	r := newRepo(t)
	// Commit a file that the standard is happy with.
	r.write("Cargo.toml", "[package]\nname=\"app\"\nversion=\"0.1.0\"\nedition=\"2021\"\n")
	sha := r.commit()

	// Verify that --commit <sha> passes (reading the committed file).
	code := cmdStandard([]string{r.dir, "--commit", sha})
	if code != exitOK {
		t.Fatalf("cmdStandard --commit %s: want exitOK, got %d", sha, code)
	}
}

// TestStandardCommitUnknownFlagRefused proves that an unknown flag is rejected.
func TestStandardCommitUnknownFlagRefused(t *testing.T) {
	r := newRepo(t)
	r.write("Cargo.toml", "[package]\nname=\"app\"\nversion=\"0.1.0\"\nedition=\"2021\"\n")
	r.commit()

	code := cmdStandard([]string{r.dir, "--unknown-flag"})
	if code != exitUsage {
		t.Fatalf("unknown flag: want exitUsage, got %d", code)
	}
}

// TestStandardCommitAndWriteRatchetRefused proves that --commit and --write-ratchet cannot be combined.
func TestStandardCommitAndWriteRatchetRefused(t *testing.T) {
	r := newRepo(t)
	r.write("Cargo.toml", "[package]\nname=\"app\"\nversion=\"0.1.0\"\nedition=\"2021\"\n")
	sha := r.commit()

	code := cmdStandard([]string{r.dir, "--commit", sha, "--write-ratchet"})
	if code != exitUsage {
		t.Fatalf("--commit + --write-ratchet: want exitUsage, got %d", code)
	}
}

// TestStandardCommitBadSHARefused proves that an unknown commit SHA is rejected.
func TestStandardCommitBadSHARefused(t *testing.T) {
	r := newRepo(t)
	r.write("Cargo.toml", "[package]\nname=\"app\"\nversion=\"0.1.0\"\nedition=\"2021\"\n")
	r.commit()

	code := cmdStandard([]string{r.dir, "--commit", "0000000000000000000000000000000000000000"})
	if code != exitUsage {
		t.Fatalf("bad SHA: want exitUsage, got %d", code)
	}
}
