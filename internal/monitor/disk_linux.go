//go:build linux

package monitor

import "syscall"

func getRootDiskGiB() float64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil {
		return float64(st.Blocks*uint64(st.Bsize)) / (1024.0 * 1024.0 * 1024.0)
	}
	return 0
}
