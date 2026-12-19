package model

import (
	"runtime"
	"slices"
)

// SupportsIdleLimit reports whether the runner can observe group CPU progress.
func SupportsIdleLimit(builderParam map[string]any) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	cgroupType, _ := builderParam["cgroupType"].(int)
	controllers, _ := builderParam["cgroupControllers"].([]string)
	// cgroup v2 exposes usage_usec in cpu.stat even without the CPU controller.
	return cgroupType == 2 || (cgroupType == 1 && slices.Contains(controllers, "cpuacct"))
}
