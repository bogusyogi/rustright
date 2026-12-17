// Command selfcheck deals the gate's end-to-end tests into parts for the machines of one qualification run.
//
//	go run ./selfcheck e2e-part k/n    Print part k of n as a pattern for `go test -run ... ./e2e`.
//
// Run from the src folder. (`gate selfcheck`, the preflight formatting check, is internal/sourcecheck.)
package main

import (
	"encoding/json"
	"fmt"
	"gate/internal/sourcecheck"
	"go/build"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// part says whether item i of n items falls in the part named "k/n": every item is in exactly one of the n parts.
// "" is everything. The parts are for running one list on several machines at once.
func part(spec string, i int) (bool, error) {
	if spec == "" {
		return true, nil
	}
	var k, n int
	if c, err := fmt.Sscanf(spec, "%d/%d", &k, &n); c != 2 || err != nil || n < 1 || k < 1 || k > n || fmt.Sprintf("%d/%d", k, n) != spec {
		return false, fmt.Errorf("a part is k/n with 1 <= k <= n, not %q", spec)
	}
	return i%n == k-1, nil
}

// e2ePart is the end-to-end tests of one part, as a pattern for go test -run. The tests are those the test files
// declare; each has a weight in e2e/weights.json (the seconds it adds to a run, measured), the median where it
// has none. The heaviest goes first to the lightest part, so the parts take about as long as each other, and
// every test is in exactly one.
func e2eParts(src string, n int) ([][]string, error) {
	return e2eDeal(src, n, nil)
}

// Match the host and build tags used by the ordinary go test command.
// The separate openfailure run inventories the opt-in findings.
func declaredTests(pattern string) (map[string]bool, error) {
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	tests := map[string]bool{}
	for _, file := range files {
		ok, err := build.Default.MatchFile(filepath.Dir(file), filepath.Base(file))
		if err != nil {
			return nil, err
		}
		if ok {
			names, err := sourcecheck.DeclaredTests(file)
			if err != nil {
				return nil, err
			}
			for name := range names {
				tests[name] = true
			}
		}
	}
	return tests, nil
}

// e2eDeal deals the tests, but those left out, into n parts by weight.
func e2eDeal(src string, n int, leave map[string]bool) ([][]string, error) {
	declared, err := declaredTests(filepath.Join(src, "e2e", "*_test.go"))
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range declared {
		if !leave[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	weights := map[string]float64{}
	raw, err := os.ReadFile(filepath.Join(src, "e2e", "weights.json"))
	if err == nil {
		err = json.Unmarshal(raw, &weights)
	}
	if err != nil || len(names) == 0 {
		return nil, fmt.Errorf("e2e/weights.json or the tests could not be read: %v", err)
	}
	var known []float64
	for _, w := range weights {
		known = append(known, w)
	}
	sort.Float64s(known)
	weight := func(name string) float64 {
		if w, ok := weights[name]; ok {
			return w
		} else if len(known) == 0 {
			return 1
		}
		return known[len(known)/2]
	}
	sort.SliceStable(names, func(a, b int) bool {
		if weight(names[a]) != weight(names[b]) {
			return weight(names[a]) > weight(names[b])
		}
		return names[a] < names[b]
	})
	parts, load := make([][]string, n), make([]float64, n)
	for _, name := range names {
		least := 0
		for i := range load {
			if load[i] < load[least] {
				least = i
			}
		}
		parts[least], load[least] = append(parts[least], name), load[least]+weight(name)
	}
	return parts, nil
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func main() {
	src, err := os.Getwd()
	if err != nil || !isFile(filepath.Join(src, "go.mod")) || !isFile(filepath.Join(src, "e2e", "weights.json")) {
		fmt.Fprintln(os.Stderr, "selfcheck: run from the gate's src folder")
		os.Exit(2)
	}
	if len(os.Args) != 3 || os.Args[1] != "e2e-part" { // go test -run "$(go run ./selfcheck e2e-part 2/3)" ./e2e
		fmt.Fprintln(os.Stderr, "usage: go run ./selfcheck e2e-part k/n")
		os.Exit(2)
	}
	var k, n int
	_, _ = fmt.Sscanf(os.Args[2], "%d/%d", &k, &n)
	parts, err := e2eParts(src, max(n, 1))
	if _, bad := part(os.Args[2], 0); bad != nil || err != nil || k < 1 {
		fmt.Fprintln(os.Stderr, "selfcheck:", bad, err)
		os.Exit(2)
	}
	fmt.Println("^(" + strings.Join(parts[k-1], "|") + ")$")
}
