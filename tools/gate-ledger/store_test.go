package main

import (
	"path/filepath"
	"testing"
)

func TestTheDriverRunsWithoutC(t *testing.T) {
	db, err := openToWrite(filepath.Join(t.TempDir(), "a b%#.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, mode string
	if err := db.QueryRow("select sqlite_version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("pragma journal_mode=wal").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode %q, %v", mode, err)
	}
	t.Log("SQLite", version)
}
