//go:build darwin || linux

package persistenthost

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

const (
	// startedGrace is how long a program has after the polite signal, as long
	// as a terminal session's programs have.
	startedGrace = 5 * time.Second
	startedPoll  = 50 * time.Millisecond
	// listBudget is the longest an archive waits to learn what an agent started.
	listBudget   = 3 * time.Second
	folderBudget = time.Second
)

// launched is what the kernel records a process was started with. Of its
// environment only the chat's session id, and whether it comes from the
// person's shell tab, are kept: the rest can hold secrets.
type launched struct {
	exe      string
	argv     []string
	session  string
	shellTab bool
	envRead  bool // false where the kernel shows no environment
	uid      int
}

// readEnv takes the two marks Orchestrator sets on what it starts, which are
// inherited from there.
func (p *launched) readEnv(env [][]byte) {
	for _, entry := range env {
		if len(entry) == 0 {
			return
		}
		p.envRead = true
		key, value, _ := bytes.Cut(entry, []byte("="))
		switch string(key) {
		case "AO_SESSION_ID":
			p.session = string(value)
		case caller.ShellTerminalEnv:
			p.shellTab = true
		}
	}
}

// goesBy lists the names a program has: its executable's and its first
// argument's.
func (p launched) goesBy() []string {
	paths := []string{p.exe}
	if len(p.argv) > 0 {
		paths = append(paths, p.argv[0])
	}
	var names []string
	for _, path := range paths {
		if path != "" {
			names = append(names, filepath.Base(path))
		}
	}
	return names
}

// name is what a log calls the program: never its arguments.
func (p launched) name() string {
	if names := p.goesBy(); len(names) > 0 {
		return names[0]
	}
	return "?"
}

// isApp is true for this app's own service, hosts and window.
func (p launched) isApp() bool {
	return slices.ContainsFunc(p.goesBy(), func(name string) bool {
		switch name {
		case "agent-orchestrator", "ao-chat-host":
			return true
		case "ao":
			return len(p.argv) > 1 && slices.Contains([]string{"daemon", "serve", "chat-host", "pty-host"}, p.argv[1])
		}
		return false
	})
}

// isPersons is true for what the person, or other programs, keep using: their
// shell tab, and a terminal multiplexer.
func (p launched) isPersons() bool {
	return p.shellTab || slices.ContainsFunc(p.goesBy(), func(name string) bool {
		return strings.HasPrefix(name, "tmux") || name == "screen" || name == "SCREEN"
	})
}

type startedOps struct {
	identities func(context.Context) (map[int]procmem.Identity, error)
	launch     func(pid int) (launched, error)
	signal     func(pid int, sig syscall.Signal) error
	self       func() int
	workingDir func(context.Context, int) (string, error)
	grace      time.Duration
	budget     time.Duration
	// folderBudget is the longest one program's folder is waited for.
	folderBudget time.Duration
	// roots names a terminal session's live panes, or its PTY host. Nil for a chat.
	roots func(context.Context) ([]ports.ProcessRoot, error)
}

func defaultStartedOps() startedOps {
	return startedOps{
		identities: procmem.Identities, launch: readLaunched, signal: syscall.Kill,
		self: os.Getpid, workingDir: aoprocess.WorkingDir,
		grace: startedGrace, budget: listBudget, folderBudget: folderBudget,
	}
}

// startedMark is what was made of a process. All but its name is handed down
// to its children.
type startedMark struct {
	proven bool // it is this chat's
	other  bool // it is another chat's
	kept   bool // it is this app's or the person's
	// doubt: nothing could be read of it or of one above it, which could then
	// be anyone's, a multiplexer included.
	doubt bool
	name  string
}

type startedList struct {
	chat  ArchivedChat
	ops   startedOps
	marks map[int]startedMark // of the agent and of every process looked at
	left  []Program           // left running in doubt
}

// ListStarted lists the programs chat's agent started, while they can still be
// found: those under the agent, and those that lost their parent but were
// started for this chat and run in its own folder. end ends those still running
// and returns the ones it signalled; call it only once the agent is confirmed
// stopped. Only what is proven to be this chat's is ended: left names what is
// left running in doubt. end is never nil.
func ListStarted(ctx context.Context, chat ArchivedChat) (end func(context.Context) ([]Program, error), left []Program, err error) {
	return listStarted(ctx, chat, defaultStartedOps())
}

// ListStartedBelow is ListStarted for a terminal session, whose programs are
// under its live panes or its PTY host, which roots names, or lost their parent.
// The roots themselves are the runtime's to end. Call it, too, before anything
// stops.
func ListStartedBelow(ctx context.Context, session ArchivedChat, roots func(context.Context) ([]ports.ProcessRoot, error)) (end func(context.Context) ([]Program, error), left []Program, err error) {
	ops := defaultStartedOps()
	ops.roots = roots
	return listStarted(ctx, session, ops)
}

func listStarted(ctx context.Context, chat ArchivedChat, ops startedOps) (func(context.Context) ([]Program, error), []Program, error) {
	nothing := func(context.Context) ([]Program, error) { return nil, nil }
	ctx, cancel := context.WithTimeout(ctx, ops.budget)
	defer cancel()
	l := &startedList{chat: chat, ops: ops, marks: map[int]startedMark{}}
	var ours []proctree.Process
	var err error
	done := make(chan struct{})
	// A lookup that hangs is left behind: it only reads.
	go func() {
		defer close(done)
		ours, err = l.lookUp(ctx)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return nothing, nil, errors.Errorf("look for what %s started: %w", chat.SessionID, ctx.Err())
	}
	if len(ours) == 0 {
		return nothing, l.left, err
	}
	return func(ctx context.Context) ([]Program, error) { return l.end(ctx, ours) }, l.left, err
}

func (l *startedList) lookUp(ctx context.Context) ([]proctree.Process, error) {
	identities, err := l.ops.identities(ctx)
	if err != nil {
		return nil, errors.Errorf("read process identities: %w", err)
	}
	ours, agentErr := l.underAgent(ctx, identities)
	below, belowErr := l.underRoots(ctx, identities)
	agentErr = errors.Join(agentErr, belowErr)
	if errors.Is(agentErr, proctree.ErrHoldsSelf) {
		return nil, agentErr
	}
	detached, err := l.detached(ctx, identities)
	return slices.Concat(ours, below, detached), errors.Join(agentErr, err)
}

// underRoots lists what is under a terminal session's roots.
//
// A tmux pane's pid has no start bound, and can have been another process's
// when identities were read, or be one's by now. So a root counts only if the
// same process holds its pid both then and after the runtime has named it.
func (l *startedList) underRoots(ctx context.Context, identities map[int]procmem.Identity) ([]proctree.Process, error) {
	if l.ops.roots == nil {
		return nil, nil
	}
	named, err := l.ops.roots(ctx)
	if err != nil {
		return nil, errors.Errorf("name the terminal's processes: %w", err)
	}
	if len(named) == 0 {
		return nil, nil
	}
	after, err := l.ops.identities(ctx)
	if err != nil {
		return nil, errors.Errorf("read process identities: %w", err)
	}
	var roots []ports.ProcessRoot
	for _, root := range named {
		before, known := identities[root.PID]
		if now, alive := after[root.PID]; known && alive && now.Start == before.Start {
			roots = append(roots, root)
		}
	}
	tree, err := proctree.Capture(identities, roots)
	if err != nil {
		return nil, err
	}
	var below []proctree.Process
	for _, p := range tree {
		if p.PID == l.ops.self() {
			return nil, proctree.ErrHoldsSelf
		}
		if slices.ContainsFunc(roots, func(root ports.ProcessRoot) bool { return root.PID == p.PID }) {
			l.marks[p.PID] = startedMark{proven: true}
			continue
		}
		below = append(below, p)
	}
	return l.judge(below, identities), nil
}

// underAgent lists what is under the chat's running agent.
func (l *startedList) underAgent(ctx context.Context, identities map[int]procmem.Identity) ([]proctree.Process, error) {
	d, err := readDescriptorContext(ctx, l.chat.DataDir, l.chat.SessionID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Errorf("find the chat host of %s: %w", l.chat.SessionID, err)
	}
	// An agent that is gone has nothing under it any more.
	if d.ProviderPID <= 1 || d.ProviderStart == "" || providerStartRecord(d.ProviderPID) != d.ProviderStart {
		return nil, nil
	}
	if inAgentGroup(d.ProviderPID, d.ProviderStart) {
		return nil, proctree.ErrHoldsSelf
	}
	shared, err := sharesAgents(l.chat.DataDir, d.PID)
	if err != nil {
		return nil, err
	}
	tree, err := proctree.Capture(identities, []ports.ProcessRoot{{PID: d.ProviderPID}})
	if err != nil || len(tree) == 0 {
		return nil, err
	}
	if slices.ContainsFunc(tree, func(p proctree.Process) bool { return p.PID == l.ops.self() }) {
		return nil, proctree.ErrHoldsSelf
	}
	if shared {
		// A shared agent with a session id of its own hands it to every chat's
		// programs, so the id then proves nothing.
		agent, err := l.ops.launch(d.ProviderPID)
		if err != nil || !agent.envRead || agent.session != "" {
			return nil, errors.Errorf("cannot tell the programs of this chat from those of others on shared agent %d", d.ProviderPID)
		}
	}
	l.marks[d.ProviderPID] = startedMark{proven: !shared}
	return l.judge(tree[1:], identities), nil
}

// detached lists the programs that lost their parent, as a server started with
// "&" does, and what is under them. The session id alone proves nothing here:
// an agent such as gpg's carries it and serves others, so the program must also
// run in the chat's own folder.
func (l *startedList) detached(ctx context.Context, identities map[int]procmem.Identity) ([]proctree.Process, error) {
	var roots []ports.ProcessRoot
	adopters := map[int]bool{1: true}
	for pid, identity := range identities {
		if _, seen := l.marks[pid]; seen || pid == l.ops.self() || !identity.StartedAt.After(l.chat.Created) {
			continue
		}
		adopts, known := adopters[identity.PPID]
		if !known {
			adopts = l.isUsersSystemd(identity.PPID, identities)
			adopters[identity.PPID] = adopts
		}
		if !adopts {
			continue
		}
		program, err := l.ops.launch(pid)
		if err != nil || program.session != l.chat.SessionID || program.uid != os.Getuid() ||
			program.isApp() || program.isPersons() {
			continue
		}
		if !l.inFolder(ctx, pid) {
			l.left = append(l.left, Program{PID: pid, Name: program.name()})
			continue
		}
		roots = append(roots, ports.ProcessRoot{PID: pid})
	}
	tree, err := proctree.Capture(identities, roots)
	if err != nil {
		return nil, err
	}
	tree = slices.DeleteFunc(tree, func(p proctree.Process) bool {
		_, seen := l.marks[p.PID]
		return seen
	})
	return l.judge(tree, identities), nil
}

// isUsersSystemd reports whether pid is the user's own "systemd --user", which
// takes in the orphans of a Linux desktop session in place of process 1.
func (l *startedList) isUsersSystemd(pid int, identities map[int]procmem.Identity) bool {
	if identities[pid].PPID != 1 {
		return false
	}
	p, err := l.ops.launch(pid)
	return err == nil && p.uid == os.Getuid() && slices.Contains(p.goesBy(), "systemd") && slices.Contains(p.argv, "--user")
}

// inFolder reports whether pid works inside the chat's own folder.
func (l *startedList) inFolder(ctx context.Context, pid int) bool {
	if l.chat.Folder == "" {
		return false
	}
	folder, err := filepath.EvalSymlinks(l.chat.Folder)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, l.ops.folderBudget)
	defer cancel()
	dir, err := l.ops.workingDir(ctx, pid)
	if err != nil {
		return false
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return false
	}
	rel, err := filepath.Rel(folder, dir)
	return err == nil && filepath.IsLocal(rel)
}

// judge returns those of found, parents before their children, that are to be
// ended, and notes those left running in doubt. What is another chat's, this
// app's or the person's is neither.
func (l *startedList) judge(found []proctree.Process, identities map[int]procmem.Identity) (ours []proctree.Process) {
	programs := make(map[int]launched, len(found))
	unread := map[int]bool{}
	// Ending a program that has one of this app's under it could end that too.
	holdsApp := map[int]bool{}
	for _, p := range slices.Backward(found) {
		program, err := l.ops.launch(p.PID)
		programs[p.PID], unread[p.PID] = program, err != nil
		if holdsApp[p.PID] || program.isApp() || p.PID == l.ops.self() {
			holdsApp[identities[p.PID].PPID] = true
		}
	}
	for _, p := range found {
		program, parent := programs[p.PID], l.marks[identities[p.PID].PPID]
		mark := startedMark{
			proven: parent.proven || program.session == l.chat.SessionID,
			other:  parent.other || program.session != "" && program.session != l.chat.SessionID,
			kept:   parent.kept || program.isApp() || program.isPersons() || p.PID == l.ops.self(),
			doubt:  parent.doubt || unread[p.PID],
			name:   program.name(),
		}
		l.marks[p.PID] = mark
		switch {
		case mark.other || mark.kept:
		case mark.proven && !mark.doubt && !holdsApp[p.PID]:
			ours = append(ours, p)
		default:
			l.left = append(l.left, Program{PID: p.PID, Name: mark.name})
		}
	}
	return ours
}

// end asks ours to exit, kills what is left after the grace, and returns those
// it signalled. What they start meanwhile is theirs too.
func (l *startedList) end(ctx context.Context, ours []proctree.Process) ([]Program, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.ops.grace+5*time.Second)
	defer cancel()
	sent := map[int]syscall.Signal{}
	signalled := func() []Program {
		programs := make([]Program, 0, len(sent))
		for pid := range sent {
			programs = append(programs, Program{PID: pid, Name: l.marks[pid].name})
		}
		slices.SortFunc(programs, func(a, b Program) int { return cmp.Compare(a.PID, b.PID) })
		return programs
	}
	sig, deadline := syscall.SIGTERM, time.Now().Add(l.ops.grace)
	for {
		identities, err := l.ops.identities(ctx)
		if err != nil {
			return signalled(), errors.Errorf("read process identities: %w", err)
		}
		ours = l.addStarted(ours, identities)
		var running []proctree.Process
		for _, p := range ours {
			if now, ok := identities[p.PID]; ok && now.Start == p.Start {
				running = append(running, p)
			}
		}
		if len(running) == 0 {
			return signalled(), nil
		}
		if !time.Now().Before(deadline) {
			if sig == syscall.SIGKILL {
				pids := make([]int, 0, len(running))
				for _, p := range running {
					pids = append(pids, p.PID)
				}
				return signalled(), errors.Errorf("processes not confirmed gone: %v", pids)
			}
			sig, deadline = syscall.SIGKILL, time.Now().Add(time.Second)
		}
		for _, p := range running {
			if sent[p.PID] != sig && l.signalIfSame(ctx, p, sig) {
				sent[p.PID] = sig
			}
		}
		time.Sleep(startedPoll)
	}
}

// addStarted adds what ours started since they were listed.
func (l *startedList) addStarted(ours []proctree.Process, identities map[int]procmem.Identity) []proctree.Process {
	all, err := proctree.Extend(slices.Clone(ours), identities)
	if err != nil {
		return ours
	}
	added := slices.DeleteFunc(all[len(ours):], func(p proctree.Process) bool {
		_, seen := l.marks[p.PID]
		return seen
	})
	return append(ours, l.judge(added, identities)...)
}

// signalIfSame signals p if its pid still names it, read again just before.
func (l *startedList) signalIfSame(ctx context.Context, p proctree.Process, sig syscall.Signal) bool {
	identities, err := l.ops.identities(ctx)
	if err != nil || p.PID <= 1 || identities[p.PID].Start != p.Start {
		return false
	}
	return l.ops.signal(p.PID, sig) == nil
}
