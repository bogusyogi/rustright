//go:build !windows

package main

import "syscall"

// diskFreeMB is the space free to this user on the disk that holds path, in MB.
func diskFreeMB(path string) (float64, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, false
	}
	return float64(st.Bavail) * float64(st.Bsize) / 1048576.0, true
}
