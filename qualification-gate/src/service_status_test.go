package main

import (
	"strings"
	"testing"
)

// The wait ending is "running" with the ids and deadlines, never "timeout" and never "pass"; a job with no deadline
// is named as cancelled.
func TestStillRunningNamesJobsAndDeadlines(t *testing.T) {
	deadlines := map[string]float64{"a": 1000, "b": 2000}
	bounded, unbounded := splitByDeadline([]string{"a", "b", "c"}, func(id string) (float64, bool) {
		d, ok := deadlines[id]
		return d, ok
	})
	if len(bounded) != 2 || len(unbounded) != 1 || unbounded[0] != "c" {
		t.Fatalf("split wrong: bounded=%v unbounded=%v", bounded, unbounded)
	}
	reply := stillRunning(M{"status": "queued"}, bounded, unbounded)
	if s := str(reply, "status"); s != "running" {
		t.Fatalf("status = %q, want running", s)
	}
	if got := objs(reply["running_jobs"]); len(got) != 2 || str(got[0], "job") != "a" {
		t.Fatalf("running_jobs = %v", reply["running_jobs"])
	}
	if d, ok := num(objs(reply["running_jobs"])[1], "deadline"); !ok || d != 2000 {
		t.Fatalf("deadline lost: %v", reply["running_jobs"])
	}
	if !strings.Contains(str(reply, "reason"), "no deadline were cancelled") {
		t.Fatalf("reason does not name the cancelled job: %q", str(reply, "reason"))
	}
}
