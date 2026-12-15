//go:build !linux && !darwin && !windows

package main

func memoryMB() (float64, float64, bool) { return 0, 0, false }

func cpuLoad() (float64, bool) { return 0, false }
