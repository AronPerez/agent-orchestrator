package persistenthost

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// ErrSharedHost refuses a forced end of a process that other chats use.
var ErrSharedHost = errors.New("chat host: other chats use this agent process")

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
	identities, err := hooks.Identities(ctx)
	if err != nil {
		return errors.Errorf("read process identities: %w", err)
	}
	var roots []ports.ProcessRoot
	// The record was written by the running host: a later start took its pid.
	if d.PID > 1 && !d.StartedAt.IsZero() {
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
	// otherChats refuses a shared host. A host that is gone serves nobody.
	otherChats := func() error {
		if !hostRunning {
			return nil
		}
		return usedByOtherChats(dataDir, sessionID, d.PID)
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
	tree = proctree.Merge(listed, tree)
	ended := false
	if hooks.Freeze != nil {
		// What was stopped runs again on every way out that did not end it: a
		// stopped shared host would hang every chat in it.
		defer func() {
			if !ended {
				proctree.ResumeTree(ctx, tree, hooks)
			}
		}()
		tree, err = proctree.FreezeTree(ctx, tree, hooks)
		if err != nil {
			return errors.Errorf("freeze chat host process tree: %w", err)
		}
		// A stopped host admits nobody, so this reading settles who uses it.
		if err := otherChats(); err != nil {
			return err
		}
	}
	if err := list(dataDir, sessionID, tree); err != nil {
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

// list records tree before anything in it is killed, so that a service that
// dies from here on still knows what to end. It refuses a tree holding this
// service, which an agent that restarted it can do.
func list(dataDir, sessionID string, tree []proctree.Process) error {
	if slices.ContainsFunc(tree, func(p proctree.Process) bool { return p.PID == os.Getpid() }) {
		return errors.New("this service runs under the agent it was asked to end")
	}
	return SaveLeftovers(dataDir, sessionID, tree)
}

// endListed ends what an earlier try listed, for a chat whose host is no longer
// recorded.
func endListed(ctx context.Context, dataDir, sessionID string, listed []proctree.Process, hooks proctree.Hooks) error {
	identities, err := hooks.Identities(ctx)
	if err != nil {
		return errors.Errorf("read process identities: %w", err)
	}
	tree, err := proctree.Extend(listed, identities)
	if err != nil {
		return err
	}
	if err := list(dataDir, sessionID, tree); err != nil {
		return err
	}
	if err := endTree(ctx, dataDir, sessionID, tree, hooks); err != nil {
		return err
	}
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
// names the host pid, or when one of them cannot be read: a shared host takes a
// chat's lock before writing the pid into it, and can be stopped in between.
func usedByOtherChats(dataDir, sessionID string, pid int) error {
	root := filepath.Join(dataDir, "chat-hosts")
	entries, err := os.ReadDir(root)
	if err != nil {
		return errors.Errorf("list the chats of chat host %d: %w", pid, err)
	}
	for _, entry := range entries {
		chat := entry.Name()
		if !entry.IsDir() || chat == sessionID {
			continue
		}
		locked, err := lockNames(filepath.Join(root, chat, "host.lock"), pid)
		if err == nil && !locked {
			var d Descriptor
			d, err = readDescriptor(dataDir, chat)
			locked = err == nil && d.PID == pid
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		}
		if err != nil {
			return errors.Errorf("%w: cannot tell which host chat %s uses: %w", ErrSharedHost, chat, err)
		}
		if locked {
			return ErrSharedHost
		}
	}
	return nil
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
