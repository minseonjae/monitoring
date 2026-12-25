//go:build !linux && !darwin && !windows

package agent

// coreKinds is not detected on this platform yet.
func coreKinds() string { return "" }
