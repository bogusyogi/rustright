package main

import (
	"os"
	"path/filepath"
	"regexp"
)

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
