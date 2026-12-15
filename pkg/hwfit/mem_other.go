//go:build !darwin && !linux && !windows

package hwfit

// DetectSystemMemoryGB returns 0 on unsupported platforms.
func DetectSystemMemoryGB() int {
	return 0
}
