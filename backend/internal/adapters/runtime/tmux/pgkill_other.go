//go:build windows

package tmux

// tmux never runs on Windows (runtimeselect picks conpty there); these stubs
// only keep the package building.

func signalProcessGroup(int, string) bool { return false }

func processGroupAlive(int) bool { return false }
