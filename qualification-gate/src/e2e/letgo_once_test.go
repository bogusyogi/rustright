package e2e_test

import (
	"os"
	"path/filepath"
	"testing"
)

// A test let a reader go twice. The second close hit the number the system had by then given to another test's
// open file, so that test hung. Letting a lock or a reader go twice must close nothing else. This test does not
// run beside the others: the number just freed must go to the files it opens next.
func TestALockOrAReaderLetGoTwiceClosesNoOtherFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "held")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []struct {
		name string
		open func(string) (func(), bool)
	}{{"lock", holdLock}, {"reader", openAsAReader}} {
		letGo, ok := kind.open(path)
		if !ok {
			t.Fatalf("the %s could not be taken", kind.name)
		}
		letGo()
		var others []*os.File
		for i := 0; i < 32; i++ { // the system gives the number just freed to one of these
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			others = append(others, f)
		}
		closeOthers := func() {
			for _, f := range others {
				_ = f.Close()
			}
		}
		t.Cleanup(closeOthers)
		letGo()
		for _, f := range others {
			if _, err := f.Stat(); err != nil {
				t.Fatalf("letting a %s go twice closed another open file: %v", kind.name, err)
			}
		}
		closeOthers()
		if again, ok := kind.open(path); !ok { // and what was let go is free to take
			t.Fatalf("the %s let go twice could not be taken again", kind.name)
		} else {
			again()
		}
	}
}
