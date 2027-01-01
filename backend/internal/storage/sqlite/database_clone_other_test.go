//go:build !linux

package sqlite

// clonesHere says whether the tests' temp folders are on a file system that AO clones on.
func clonesHere() bool { return platformCloneSupported }
