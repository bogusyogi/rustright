package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Each node --test writes a private receipt from its event stream. Human summaries
// share stdout with other commands and an empty file can register as a passing file.
const nodeReporter = `import {relative} from 'node:path';
export default async function* report(events) {
  let valid = true, passed = 0;
  for await (const {type, data} of events) {
    if (type === 'test:fail' || data.skip || data.todo) valid = false;
    if (type === 'test:pass' && data.details.type === 'test') {
      const fileOnly = !data.entryFile && data.line === 1 && data.column === 1 &&
        data.file && relative(process.cwd(), data.file) === data.name;
      if (!fileOnly) passed++;
    }
    if (type === 'test:summary' && !data.file) {
      const c = data.counts;
      yield valid && data.success && passed > 0 && c.passed === passed &&
        c.tests === passed && !c.skipped && !c.todo && !c.failed && !c.cancelled ? 'pass' : 'fail';
    }
  }
}`

func nodeMain(real string, args []string) int {
	witness, lane := os.Getenv("GATE_REFUSAL_WITNESS"), os.Getenv("GATE_LANE")
	if i := slices.Index(args, "--test"); i >= 0 && strings.HasPrefix(args[0], "-") && witness != "" && (lane == "test" || lane == "check") {
		dir := witness + ".node"
		if err := os.MkdirAll(dir, 0700); err != nil {
			recordRefusal(err.Error())
			return 1
		}
		// Reserve a failing receipt first, even if the runner dies before loading its reporters.
		receipt, err := os.CreateTemp(dir, "suite-")
		if err != nil {
			recordRefusal(err.Error())
			return 1
		}
		receipt.Close()
		extra := []string{"--test-reporter=data:text/javascript;base64," + base64.StdEncoding.EncodeToString([]byte(nodeReporter)), "--test-reporter-destination=" + receipt.Name()}
		has := func(flag string) bool {
			return slices.ContainsFunc(args, func(arg string) bool { return arg == flag || strings.HasPrefix(arg, flag+"=") })
		}
		if !has("--test-reporter") {
			extra = append(extra, "--test-reporter=spec")
		}
		if !has("--test-reporter-destination") {
			extra = append(extra, "--test-reporter-destination=stdout")
		}
		args = slices.Insert(args, i+1, extra...)
	}
	return passThrough("gate: node:", real, args)
}

// A declaration that never reached the runner cannot borrow another suite's pass.
var declaredNodeTests = regexp.MustCompile(`(?i)(?:^|[\s&|;(\\/"'])node(?:\.exe)?["']?\s+--test(?:\s|$)`)

func nodeTestsCompleted(cmd, dir string) bool {
	receipts, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) || len(receipts) < len(declaredNodeTests.FindAllStringIndex(cmd, -1)) {
		return false
	}
	for _, file := range receipts {
		if readText(filepath.Join(dir, file.Name())) != "pass" {
			return false
		}
	}
	return true
}
