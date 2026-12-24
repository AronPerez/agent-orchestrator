package sessionmanager

import (
	"context"
	"path/filepath"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type keepStartedKey struct{}

// KeepStartedPrograms marks ctx for an end of a session that is not the person
// archiving it, such as a replacement or a move: what its agent started stays.
func KeepStartedPrograms(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepStartedKey{}, true)
}

// KeepsStartedPrograms reports whether ctx was marked by KeepStartedPrograms.
func KeepsStartedPrograms(ctx context.Context) bool {
	return ctx.Value(keepStartedKey{}) != nil
}

// listStartedPrograms lists what an archived session's agent started, while it
// can still be found, and returns what ends it. Call that only once the agent is
// confirmed stopped. Best effort: the archive never fails for such a program.
// The logs name processes only by pid and program.
func (m *Manager) listStartedPrograms(ctx context.Context, rec domain.SessionRecord) func() {
	chat := domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat
	if KeepsStartedPrograms(ctx) || (chat && m.chat == nil) || (!chat && m.listTerminalStarted == nil) {
		return func() {}
	}
	warn := func(msg string, err error) {
		if err != nil {
			m.logger.Warn(msg, "sessionID", rec.ID, "error", pathInError.ReplaceAllString(err.Error(), "<path>"))
		}
	}
	session := persistenthost.ArchivedChat{
		DataDir: m.dataDir, SessionID: string(rec.ID), Created: rec.CreatedAt, Folder: m.ownFolder(ctx, rec),
	}
	var (
		end  func(context.Context) ([]persistenthost.Program, error)
		left []persistenthost.Program
		err  error
	)
	if chat {
		end, left, err = m.listChatStarted(ctx, session)
	} else {
		roots, rootsErr := m.terminalRoots(ctx, rec)
		warn("archive: could not look below the session's terminal", rootsErr)
		end, left, err = m.listTerminalStarted(ctx, session, roots)
	}
	warn("archive: could not look for everything the agent started", err)
	if len(left) > 0 {
		m.logger.Warn("archive: left programs running, not proven to be this session's",
			"sessionID", rec.ID, "count", len(left), "programs", left)
	}
	return func() {
		ended, err := end(ctx)
		if len(ended) > 0 {
			m.logger.Info("archive: ended programs the agent started",
				"sessionID", rec.ID, "count", len(ended), "programs", ended)
		}
		warn("archive: programs the agent started may still be running", err)
	}
}

// terminalRoots names the processes a terminal session's programs are under: its
// live panes, or its PTY host.
func (m *Manager) terminalRoots(ctx context.Context, rec domain.SessionRecord) ([]ports.ProcessRoot, error) {
	handle := runtimeHandle(rec.Metadata)
	inspector, ok := m.runtime.(ports.RuntimeProcessRootBoundInspector)
	if handle.ID == "" || !ok {
		return nil, nil
	}
	return inspector.BoundedProcessRoots(ctx, handle)
}

// ownFolder is the workspace folder rec has to itself, or "" when it has none:
// that a program runs in the project's folder says nothing about whose it is.
func (m *Manager) ownFolder(ctx context.Context, rec domain.SessionRecord) string {
	folder := rec.Metadata.WorkspacePath
	if folder == "" {
		return ""
	}
	project, err := m.loadSessionProject(ctx, rec)
	if err != nil || project.Path == "" {
		return ""
	}
	resolved := func(path string) string {
		if target, err := filepath.EvalSymlinks(path); err == nil {
			return target
		}
		return path
	}
	if pathWithin(resolved(folder), resolved(project.Path)) {
		return ""
	}
	return folder
}
