package persistenthost

import "strings"

// StartRecord tells pid from a later process with its number: "<boot id> <kernel
// start>", or "" when either cannot be read.
func StartRecord(pid int) string { return providerStartRecord(pid) }

// BeforeThisBoot reports that record, a StartRecord, is from an earlier boot.
func BeforeThisBoot(record string) bool {
	boot, _, _ := strings.Cut(record, " ")
	current, err := currentBootIdentity()
	return err == nil && priorBootIdentity(boot, current)
}

// LeaveAgentGroup moves this service out of the process group of the agent
// recorded as pid and record, if it is in it. On an error, signal nothing.
func LeaveAgentGroup(pid int, record string) error { return leaveAgentGroup(pid, record) }
