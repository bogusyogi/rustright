package main

import "testing"

func TestRetainedTypedReaderDistinguishesNullFromGenuineEmptyRecord(t *testing.T) {
	dir := t.TempDir()
	path := testExesFile(dir)
	const producer = "cargo test --no-run"
	c, _ := parseCargoTest(producer)
	if err := writeBytes(path, []byte("null\n")); err != nil {
		t.Fatal(err)
	}
	if got := readState[map[string]testSet](path); got != nil || testExesKept(dir, producer) {
		t.Fatalf("null is not a valid empty record: %v", got)
	}
	if err := writeJSON(path, map[string]testSet{c.key(): {Exes: []testExe{}}}); err != nil {
		t.Fatal(err)
	}
	if got := readState[map[string]testSet](path); len(got) != 1 || !testExesKept(dir, producer) {
		t.Fatalf("genuine empty program set was not admitted: %v", got)
	}
}
