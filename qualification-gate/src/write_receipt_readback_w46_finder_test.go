package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifiedAtomicWriteChecksExactStageReceiptReadback(t *testing.T) {
	for _, name := range []string{"preflight.json", "build.json", "test.json"} {
		for _, fault := range []string{"exact", "missing", "replaced"} {
			t.Run(name+"/"+fault, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), name)
				raw := encodeJSON(M{"status": "pass", "commit": "selected"})
				observed := 0
				readback := func(at string) string {
					observed++
					if at != path || fileDigest(at) != sha256Hex(raw) {
						t.Fatal("readback ran before the expected atomic write")
					}
					switch fault {
					case "missing":
						if err := os.Remove(at); err != nil {
							t.Fatal(err)
						}
					case "replaced":
						if err := writeBytes(at, encodeJSON(M{"status": "pass", "commit": "other"})); err != nil {
							t.Fatal(err)
						}
					}
					return fileDigest(at)
				}
				err := writeBytes(path, raw, readback)
				if observed != 1 || fault == "exact" && err != nil ||
					fault != "exact" && (err == nil || !strings.Contains(err.Error(), path)) {
					t.Errorf("exact stage proof mismatch: readbacks=%d error=%v", observed, err)
				}
			})
		}
	}
}
