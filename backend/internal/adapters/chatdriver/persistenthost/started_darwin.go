package persistenthost

import (
	"bytes"
	"encoding/binary"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// readLaunched reads pid's KERN_PROCARGS2 record: argc, the executable path and
// its padding, the arguments, then the environment. macOS leaves the
// environment out for Apple's own programs, such as zsh and sleep.
func readLaunched(pid int) (launched, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return launched{}, errors.Errorf("read the arguments of process %d: %w", pid, err)
	}
	if len(data) < 4 {
		return launched{}, errors.Errorf("read the arguments of process %d: short record", pid)
	}
	argc := int(binary.NativeEndian.Uint32(data))
	exe, rest, _ := bytes.Cut(data[4:], []byte{0})
	fields := bytes.Split(bytes.TrimLeft(rest, "\x00"), []byte{0})
	if argc < 0 || argc > len(fields) {
		return launched{}, errors.Errorf("read the arguments of process %d: bad record", pid)
	}
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return launched{}, errors.Errorf("read the owner of process %d: %w", pid, err)
	}
	program := launched{exe: string(exe), uid: int(proc.Eproc.Ucred.Uid)}
	for _, arg := range fields[:argc] {
		program.argv = append(program.argv, string(arg))
	}
	program.readEnv(fields[argc:])
	return program, nil
}
