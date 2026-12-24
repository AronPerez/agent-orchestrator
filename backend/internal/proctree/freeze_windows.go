//go:build windows

package proctree

// Freeze is nil on Windows, which has no stop signal. Windows keeps a dead
// parent's pid on its children instead, so a descendant spawned during the
// kill is still found by its parent pid.
var Freeze func(pid int) error

// Resume has nothing to undo on Windows, where nothing is frozen.
func Resume(int) error { return nil }
