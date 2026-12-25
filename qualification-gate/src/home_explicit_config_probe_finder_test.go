package main

import (
	"path/filepath"
	"testing"
)

func TestExplicitGateHomeSkipsTheAccountConfigProbe(t *testing.T) {
	explicit, configured := t.TempDir(), t.TempDir()
	prev := recordedHome
	var reads int
	recordedHome = func() string {
		reads++
		return configured
	}
	t.Cleanup(func() { recordedHome = prev })

	t.Setenv("GATE_HOME", explicit)
	if got := p("state"); got != filepath.Join(explicit, "state") || reads != 0 {
		t.Errorf("explicit GATE_HOME path = %q, config reads = %d; want explicit path and no config read", got, reads)
	}

	t.Setenv("GATE_HOME", "")
	reads = 0
	if got := p("state"); got != filepath.Join(configured, "state") || reads != 1 {
		t.Errorf("unset GATE_HOME path = %q, config reads = %d; want configured path and one config read", got, reads)
	}
}
