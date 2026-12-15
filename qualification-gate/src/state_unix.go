//go:build !windows

package main

import "os"

func openStateFile(path string) (*os.File, error) { return os.Open(path) }
func replaceFile(from, to string) error           { return os.Rename(from, to) }
