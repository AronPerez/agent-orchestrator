package persistenthost

import (
	"bytes"
	"os"
	"strconv"
	"syscall"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// readLaunched reads what /proc records pid was started with. The environment
// of a process that is not dumpable cannot be read.
func readLaunched(pid int) (launched, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	cmdline, err := os.ReadFile(dir + "/cmdline") //nolint:gosec // /proc path built from a pid.
	if err != nil {
		return launched{}, errors.Errorf("read the arguments of process %d: %w", pid, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return launched{}, errors.Errorf("read the owner of process %d: %w", pid, err)
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return launched{}, errors.Errorf("read the owner of process %d: not reported", pid)
	}
	program := launched{uid: int(owner.Uid)}
	program.exe, _ = os.Readlink(dir + "/exe") // empty for another user's process
	for _, arg := range bytes.Split(bytes.TrimSuffix(cmdline, []byte{0}), []byte{0}) {
		program.argv = append(program.argv, string(arg))
	}
	if env, err := os.ReadFile(dir + "/environ"); err == nil { //nolint:gosec // /proc path built from a pid.
		program.readEnv(bytes.Split(env, []byte{0}))
	}
	return program, nil
}
