//go:build !windows && !darwin && (!linux || android)

package sysinfo

// Android's app logs its device details separately.
func describe() string { return "" }
