package main

import (
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Keep observer state out of the child's environment and all build keys.
var commandStages sync.Map

func (s historySpan) bindCommand(log string) func() {
	if s.h == nil {
		return func() {}
	}
	commandStages.Store(log, s)
	return func() { commandStages.Delete(log) }
}

func (h *historyWriter) declarations(w *Workspace, selection string) {
	for i, name := range w.declared {
		if historyToken.MatchString(name) && !strings.Contains(name, "..") {
			h.emit("gate.input.observed", time.Now(), M{"input_kind": "declared_package", "workspace": w.ID, "selection": selection, "ordinal": i, "input_count": len(w.declared), "role": name}, "")
		}
	}
}

// One observation per launched command, including a shared invocation only once.
// Keep stage totals separate from the work nested inside them.
func observeCommand(log, cmd string, start time.Time) func(time.Time, int, bool, bool, *cargoTimingWriter) {
	v, ok := commandStages.Load(log)
	if !ok {
		return func(time.Time, int, bool, bool, *cargoTimingWriter) {}
	}
	s := v.(historySpan)
	d := M{"input_kind": "command", "event": "start", "command_id": randomHex(12), "stage_id": s.fields["stage_id"]}
	for _, k := range []string{"workspace", "job_id", "class"} {
		if val := s.fields[k]; val != nil {
			d[k] = val
		}
	}
	switch {
	case strings.Contains(" "+cmd+" ", " --no-run "):
		d["workload_class"] = "test_compile"
	case d["class"] == "test" || strings.Contains(cmd, " --doc"):
		d["workload_class"] = "test_execution"
	case d["class"] == "package":
		d["workload_class"] = "package"
	case strings.HasPrefix(cmd, "cargo build ") || strings.HasPrefix(cmd, "go build "):
		d["workload_class"] = "compile"
	case strings.HasPrefix(cmd, "cargo check ") || strings.HasPrefix(cmd, "cargo clippy "):
		d["workload_class"] = "check"
	default:
		d["workload_class"] = "step"
	}
	if strings.HasPrefix(filepath.Base(log), "cohort-") {
		var names []string
		args := strings.Fields(cmd)
		for i, a := range args {
			if a == "-p" && i+1 < len(args) && historyToken.MatchString(args[i+1]) && !strings.Contains(args[i+1], "..") {
				names = append(names, args[i+1])
			}
		}
		if len(names) > 0 {
			d["workspace_count"] = len(names)
			if len(strings.Join(names, " ")) < 3500 {
				d["workspaces"] = names
			}
		}
	}
	s.h.emit("gate.input.observed", start, cloneHistory(d), "")
	return func(end time.Time, code int, late, cancel bool, w *cargoTimingWriter) {
		d["event"] = "end"
		d["exit_code"], d["timed_out"], d["cancel_requested"] = code, late, cancel
		d["elapsed_ms"] = float64(end.Sub(start)) / float64(time.Millisecond)
		if w != nil {
			w.mu.Lock()
			if w.built+w.fresh > 0 {
				d["built_units"], d["reused_units"], d["count_basis"] = w.built, w.fresh, "artifact_occurrences"
			} else if w.compiles+w.reuses > 0 {
				d["built_units"], d["reused_units"], d["count_basis"] = w.compiles, w.reuses, "cargo_text_lines"
			}
			w.mu.Unlock()
			d["counts_complete"] = false
		}
		s.h.emit("gate.input.observed", end, d, "")
	}
}
