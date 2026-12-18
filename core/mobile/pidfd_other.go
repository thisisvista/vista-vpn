//go:build !android

package mobile

// checkPidfd is required only by Android's process-start compatibility path.
func checkPidfd() {}
