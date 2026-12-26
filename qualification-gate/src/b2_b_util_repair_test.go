package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestP042 a marker's bytes are synced before the rename gives them their name, and a failed sync names nothing (P042, 26 December 2026).
func TestP042(t *testing.T) {
	saved := syncFileB
	t.Cleanup(func() { syncFileB = saved })
	path := filepath.Join(t.TempDir(), "marker.json")
	named := true
	syncFileB = func(f *os.File) error {
		_, err := os.Stat(path)
		named = err == nil
		return errors.New("power lost before the sync")
	}
	if err := writeBytes(path, []byte("{}\n")); err == nil {
		t.Error("a marker whose sync failed was written without an error")
	}
	if named {
		t.Error("the marker took its name before its bytes were synced")
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a marker whose sync failed is under its name")
	}
}

// TestP042SyncedMarkerIsWhole a marker written with a sync that works reads back whole (P042, 26 December 2026).
func TestP042SyncedMarkerIsWhole(t *testing.T) {
	saved := syncFileB
	t.Cleanup(func() { syncFileB = saved })
	synced := 0
	syncFileB = func(f *os.File) error { synced++; return f.Sync() }
	path := filepath.Join(t.TempDir(), "marker.json")
	if err := writeBytes(path, []byte("{\"ok\":true}\n")); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{\"ok\":true}\n" || synced != 1 {
		t.Errorf("the marker reads %q after %d syncs", raw, synced)
	}
}
