//go:build !linux

package api

func getDiskUsage() (totalGB, usedGB, availGB float64) {
	return 0, 0, 0
}
