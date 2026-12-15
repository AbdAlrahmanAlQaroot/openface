//go:build !linux && !darwin

package localrun

func waitUntilExitNoReap(_ int) bool { return false }
