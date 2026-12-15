//go:build ignore

// A stand-in "real" native tool that counts its own starts: each start leaves a file named start-<pid> in the folder
// TOOLLOG names, then it answers a version question with one line.
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if dir := os.Getenv("TOOLLOG"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("start-%d", os.Getpid())), []byte("start\n"), 0o644)
	}
	fmt.Println("counting tool 1.0")
}
