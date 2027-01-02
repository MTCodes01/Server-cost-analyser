//go:build !linux

package monitor

func getRootDiskGiB() float64 {
	return 0
}
