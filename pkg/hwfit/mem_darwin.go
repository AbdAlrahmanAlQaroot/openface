//go:build darwin

package hwfit

import "golang.org/x/sys/unix"

// DetectSystemMemoryGB detects total physical / unified memory in GB on macOS via sysctl hw.memsize.
func DetectSystemMemoryGB() int {
	memBytes, err := unix.SysctlUint64("hw.memsize")
	if err != nil || memBytes == 0 {
		return 0
	}
	return bytesToRoundedGB(memBytes)
}
