//go:build linux

package api

import (
	"syscall"

	"server-cost-analyser/internal/cost"
)

func getDiskUsage() (totalGB, usedGB, availGB float64) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs("/", &stat); err == nil {
		totalGB = float64(stat.Blocks*uint64(stat.Bsize)) / cost.BytesPerGB
		availGB = float64(stat.Bavail*uint64(stat.Bsize)) / cost.BytesPerGB
		usedGB = totalGB - availGB
	}
	return
}
