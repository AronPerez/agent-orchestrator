package persistenthost

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// staleSlack covers clock steps and the coarseness of process start times.
const staleSlack = time.Minute

// recordsBootStart is true where a process's boot and leader start can be read.
// A var so tests can take the other path.
var recordsBootStart = runtime.GOOS == "darwin" || runtime.GOOS == "linux"

// ErrSharedHost refuses a forced end of a process that other chats use.
var ErrSharedHost = errors.New("chat host: other chats use this agent process")

var errUnderAgent = errors.New("this service runs under the agent it was asked to end")

// ForceEnd ends sessionID's chat host and every process under it, for an agent
// a normal stop could not end. A nil error means all of them are proven gone.
// It signals only processes proven to be the host's, never a process that other
// chats use. The launch records stay, so the conversation is not resumed before
// the computer restarts. What it cannot confirm gone stays listed on disk, and
// the next try ends that too.
func ForceEnd(ctx context.Context, dataDir, sessionID string) error {
	return forceEnd(ctx, dataDir, sessionID, proctree.DefaultHooks())
}

func forceEnd(ctx context.Context, dataDir, sessionID string, hooks proctree.Hooks) error {
	listed, err := readLeftovers(dataDir, sessionID)
	if err != nil {
		return err
	}
	if err := retirePriorBootHostOwnership(dataDir, sessionID); err != nil {
		return err
	}
	d, err := readDescriptorContext(ctx, dataDir, sessionID)
	if errors.Is(err, os.ErrNotExist) && len(listed) > 0 {
		return endListed(ctx, dataDir, sessionID, listed, hooks)
	}
	if err != nil {
		return errors.Errorf("find the chat host of %s: %w", sessionID, err)
	}
	if d.ProviderPID == 0 {
		return errors.Errorf("chat host %d recorded no agent, so none can be proven gone", d.PID)
	}
	// A service started from the agent's shell, whose starter exited, is no longer
	// in the agent's tree but still in its group, which is ended as a whole.
	if ownProcessGroup() == d.ProviderPID {
		return errUnderAgent
	}
	identities, err := hooks.Identities(ctx)
	if err != nil {
		return errors.Errorf("read process identities: %w", err)
	}
	var roots []ports.ProcessRoot
	// The record was written by the running host: a later start took its pid. One
	// that took it at once is told apart by the start the host recorded.
	hostStart := hostStartRecord(d.PID, identities)
	if _, running := identities[d.PID]; running && d.HostStart != "" && hostStart == "" {
		return errors.Errorf("cannot tell whether process %d is the chat host", d.PID)
	}
	if d.PID > 1 && !d.StartedAt.IsZero() && (d.HostStart == "" || hostStart == d.HostStart) {
		roots = append(roots, ports.ProcessRoot{PID: d.PID, StartedBy: d.StartedAt})
	}
	// A killed host leaves its agent with another parent.
	agentRunning := d.ProviderPID > 1 && d.ProviderStart != "" && providerStartRecord(d.ProviderPID) == d.ProviderStart
	if agentRunning {
		roots = append(roots, ports.ProcessRoot{PID: d.ProviderPID})
	}
	tree, err := proctree.Capture(identities, roots)
	if err != nil {
		return err
	}
	hostRunning := len(tree) > 0 && tree[0].PID == d.PID
	var host proctree.Process
	if hostRunning {
		host = tree[0]
	}
	// otherChats refuses a shared host. A host that is gone serves nobody.
	otherChats := func() error {
		if !hostRunning {
			return nil
		}
		return usedByOtherChats(dataDir, sessionID, host)
	}
	if err := otherChats(); err != nil {
		return err
	}
	// Where nothing can hold a new chat off a shared host, it is not ended.
	if hostRunning && hooks.Freeze == nil {
		shared, err := sharesAgents(dataDir, d.PID)
		if err != nil {
			return err
		}
		if shared {
			return ErrSharedHost
		}
	}
	ended := false
	// What was stopped runs again on every way out that did not end it: a
	// stopped shared host would hang every chat in it.
	defer func() {
		if !ended {
			proctree.ResumeTree(ctx, tree, hooks)
		}
	}()
	tree, err = holdTree(ctx, proctree.Merge(listed, tree), hooks)
	if err != nil {
		return err
	}
	// A stopped host admits nobody, so this reading settles who uses it.
	if hooks.Freeze != nil {
		if err := otherChats(); err != nil {
			return err
		}
	}
	// Listed before anything is killed, so that a service that dies from here on
	// still knows what to end.
	if err := SaveLeftovers(dataDir, sessionID, tree); err != nil {
		return err
	}
	if agentRunning && hooks.Freeze != nil {
		// Its group also holds what it started and then lost as a child.
		killProviderGroup(d.ProviderPID)
	}
	if err := endTree(ctx, dataDir, sessionID, tree, hooks); err != nil {
		return err
	}
	// A process the agent lost as a child is found only by its group.
	if !endProviderGroup(d.ProviderPID, d.ProviderStart) {
		return errors.Errorf("the process group of agent %d is not proven empty", d.ProviderPID)
	}
	ended = true
	return SaveLeftovers(dataDir, sessionID, nil)
}

// holdTree adds what tree has started since it was captured and, where
// processes can be stopped, stops all of it, so that nothing more is started
// while it is ended. It refuses a tree holding this service, which an agent that
// restarted it can do, and never stops it: a service that stopped itself would
// stay stopped.
func holdTree(ctx context.Context, tree []proctree.Process, hooks proctree.Hooks) ([]proctree.Process, error) {
	identities, err := hooks.Identities(ctx)
	if err != nil {
		return tree, errors.Errorf("read process identities: %w", err)
	}
	if tree, err = proctree.Extend(tree, identities); err != nil {
		return tree, err
	}
	self := os.Getpid()
	isSelf := func(p proctree.Process) bool { return p.PID == self }
	if slices.ContainsFunc(tree, isSelf) {
		return slices.DeleteFunc(tree, isSelf), errUnderAgent
	}
	if hooks.Freeze == nil {
		return tree, nil
	}
	// FreezeTree reads again and stops what is new in one step, so the step that
	// stops leaves this service alone too.
	shown, freeze := false, hooks.Freeze
	hooks.Freeze = func(pid int) error {
		if pid == self {
			shown = true
			return nil
		}
		return freeze(pid)
	}
	tree, err = proctree.FreezeTree(ctx, tree, hooks)
	if shown {
		return slices.DeleteFunc(tree, isSelf), errUnderAgent
	}
	if err != nil {
		return tree, errors.Errorf("freeze chat host process tree: %w", err)
	}
	return tree, nil
}

// hostStartRecord is the start a chat host records for itself and a forced end
// compares: "<boot> <start>", as hosts already running recorded it, and where
// that cannot be read (Windows, BSD) the start identities shows for pid.
func hostStartRecord(pid int, identities map[int]procmem.Identity) string {
	if recordsBootStart {
		return providerStartRecord(pid)
	}
	return identities[pid].Start
}

// endListed ends what an earlier try listed, for a chat whose host is no longer
// recorded.
func endListed(ctx context.Context, dataDir, sessionID string, listed []proctree.Process, hooks proctree.Hooks) error {
	tree, ended := listed, false
	defer func() {
		if !ended {
			proctree.ResumeTree(ctx, tree, hooks)
		}
	}()
	tree, err := holdTree(ctx, listed, hooks)
	if err != nil {
		return err
	}
	if err := SaveLeftovers(dataDir, sessionID, tree); err != nil {
		return err
	}
	if err := endTree(ctx, dataDir, sessionID, tree, hooks); err != nil {
		return err
	}
	ended = true
	return SaveLeftovers(dataDir, sessionID, nil)
}

// endTree kills tree, which is already listed. What is not confirmed gone stays
// listed.
func endTree(ctx context.Context, dataDir, sessionID string, tree []proctree.Process, hooks proctree.Hooks) error {
	left, err := proctree.Kill(ctx, tree, hooks)
	if len(left) == 0 {
		return err
	}
	pids := make([]int, 0, len(left))
	for _, p := range left {
		pids = append(pids, p.PID)
	}
	return errors.Join(err, errors.Errorf("processes not confirmed gone: %v", pids), SaveLeftovers(dataDir, sessionID, left))
}

// usedByOtherChats returns ErrSharedHost when another chat's lock or record
// names host, or when one of them cannot be read: a shared host takes a chat's
// lock before writing the pid into it, and can be stopped in between.
func usedByOtherChats(dataDir, sessionID string, host proctree.Process) error {
	root := filepath.Join(dataDir, "chat-hosts")
	entries, err := os.ReadDir(root)
	if err != nil {
		return errors.Errorf("list the chats of chat host %d: %w", host.PID, err)
	}
	for _, entry := range entries {
		chat := entry.Name()
		if !entry.IsDir() || chat == sessionID {
			continue
		}
		used, err := chatUses(dataDir, chat, host)
		if err != nil {
			return errors.Errorf("%w: cannot tell which host chat %s uses: %w", ErrSharedHost, chat, err)
		}
		if used {
			return ErrSharedHost
		}
	}
	return nil
}

// chatUses reports whether chat's lock or record names host.
func chatUses(dataDir, chat string, host proctree.Process) (bool, error) {
	dir := filepath.Join(dataDir, "chat-hosts", chat)
	if lock := filepath.Join(dir, "host.lock"); !writtenBefore(lock, host.StartedAt) {
		if named, err := lockNames(lock, host.PID); err != nil || named {
			return named, err
		}
	}
	if writtenBefore(filepath.Join(dir, "host.json"), host.StartedAt) {
		return false, nil
	}
	d, err := readDescriptor(dataDir, chat)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && d.PID == host.PID, err
}

// writtenBefore reports whether the file at path was last written before the
// process that started then, so it cannot name it. An unknown start proves
// nothing.
func writtenBefore(path string, started time.Time) bool {
	info, err := os.Stat(path)
	return err == nil && !started.IsZero() && info.ModTime().Before(started.Add(-staleSlack))
}

// lockNames reports whether the lock at path names pid. No lock names nobody; an
// empty or unreadable one is an error.
func lockNames(path string, pid int) (bool, error) {
	owner, err := os.ReadFile(path) //nolint:gosec // AO-owned directory listing.
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	other, err := strconv.Atoi(strings.TrimSpace(string(owner)))
	return other == pid, err
}

// sharesAgents reports whether pid is a host that can admit more chats.
func sharesAgents(dataDir string, pid int) (bool, error) {
	for _, servers := range []string{codexServersDir, claudeServersDir} {
		records, err := launchReadyRecords(filepath.Join(dataDir, servers))
		if err != nil {
			return false, errors.Errorf("find the shared host of chat host %d: %w", pid, err)
		}
		if slices.ContainsFunc(records, func(r launchReady) bool { return r.HostPID == pid }) {
			return true, nil
		}
	}
	return false, nil
}
