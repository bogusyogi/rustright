package main

import "testing"

func TestRetainedCargoNullRecordIsNotACompletedEmptySet(t *testing.T) {
	const cmd = "cargo test --no-run"
	c, _ := parseCargoTest(cmd)
	target := t.TempDir()
	for _, tc := range []struct {
		record any
		want   bool
	}{
		{testSet{}, true}, // the real zero-set object can have a null executable list
		{nil, false},      // a null record has no complete set object
	} {
		if err := writeJSON(testExesFile(target), M{c.key(): tc.record}); err != nil {
			t.Fatal(err)
		}
		if got := testExesKept(target, cmd); got != tc.want {
			t.Errorf("record %#v: retained=%v, want %v", tc.record, got, tc.want)
		}
	}
}
