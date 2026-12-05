//go:build !linux && !darwin && !windows

package main

func memoryMB() (float64, float64, bool) { return 0, 0, false }
