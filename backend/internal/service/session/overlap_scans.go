package session

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/process"
)

const projectOverlapColdInterval = 4 * time.Minute

type projectOverlapScans struct {
	bySession map[domain.SessionID]*projectOverlapScan
	nextCold  time.Time
}

type overlapScanPass struct {
	name           string
	rootsBySession map[domain.SessionID][]string
	dirtyRoots     map[string]struct{}
	dirty          bool
	degraded       bool
}

type projectOverlapScan struct {
	root     string
	baseSHA  string
	baseRef  string
	started  time.Time
	manifest WorkspaceManifest
	valid    bool
	inactive bool
}

func newProjectOverlapScans() *projectOverlapScans {
	return &projectOverlapScans{bySession: make(map[domain.SessionID]*projectOverlapScan)}
}

func (s *Service) overlapSessionInactive(record domain.SessionRecord) bool {
	if s.runtimeIsUnreachable(record.ID) || record.ProvisionState.IsProvisioning() {
		return false
	}
	return record.RuntimeReleased() ||
		(domain.NormalizeSessionMode(record.Mode) == domain.SessionModeChat && record.HibernatedAt != nil)
}

func (s *Service) reconcileScannedProjectOverlapNotices(ctx context.Context, projectID domain.ProjectID, scans *projectOverlapScans, pass overlapScanPass) (projectOverlapNoticeReconcileState, error) {
	store, ok := s.store.(projectOverlapNoticeStore)
	if !ok || s.overlapNudger == nil || projectID == "" {
		return projectOverlapNoticeReconcileState{}, nil
	}
	unlock := s.lockProjectOverlapNotices(projectID)
	defer unlock()

	scans.nextCold = time.Time{}
	project, active, err := s.activeProjectOverlapSessions(ctx, projectID)
	if err != nil {
		return projectOverlapNoticeReconcileState{}, err
	}
	previous := scans.bySession
	scans.bySession = make(map[domain.SessionID]*projectOverlapScan, len(active))
	liveRoots := make(map[string]bool, len(active))
	for _, record := range active {
		if !s.overlapSessionInactive(record) {
			for _, root := range pass.rootsBySession[record.ID] {
				liveRoots[root] = true
			}
		}
	}
	for _, record := range active {
		meta := record.Metadata
		scan := previous[record.ID]
		if scan == nil || scan.root != meta.WorkspacePath || scan.baseSHA != meta.DiffBaseSHA || scan.baseRef != meta.DiffBaseRef {
			scan = &projectOverlapScan{root: meta.WorkspacePath, baseSHA: meta.DiffBaseSHA, baseRef: meta.DiffBaseRef}
		}
		roots := pass.rootsBySession[record.ID]
		for _, root := range roots {
			absolute, _ := filepath.Abs(root)
			if _, changed := pass.dirtyRoots[absolute]; changed {
				scan.valid = false
			}
		}
		if pass.dirty {
			scan.valid = false
		}
		scan.inactive = len(roots) > 0 && !pass.degraded && !slices.ContainsFunc(roots, func(root string) bool { return liveRoots[root] })
		scans.bySession[record.ID] = scan
	}

	// Prioritize live work, then give the oldest cold scans the first slots.
	sort.SliceStable(active, func(i, j int) bool {
		a, b := scans.bySession[active[i].ID], scans.bySession[active[j].ID]
		if a.inactive != b.inactive {
			return !a.inactive
		}
		return a.started.Before(b.started)
	})
	scanStarted := time.Now()
	result, err := collectProjectOverlaps(ctx, project, active, func(ctx context.Context, record domain.SessionRecord) (WorkspaceManifest, error) {
		scan := scans.bySession[record.ID]
		deadline := scan.started.Add(projectOverlapColdInterval)
		if scan.valid && ((scan.inactive && scanStarted.Before(deadline)) || (!scan.inactive && pass.name == "cold")) {
			return scan.manifest, nil
		}
		var gitCommands overlapGitCommands
		if s.logger != nil {
			ctx = process.ObserveGitCommands(ctx, gitCommands.record)
			s.logger.DebugContext(ctx, "collision radar scan started", "projectID", projectID, "root", scan.root, "pass", pass.name)
		}
		scan.started = time.Now()
		manifest, err := s.ReconcileWorkspaceManifest(ctx, record.ID)
		scan.valid = err == nil && !manifest.Degraded
		if err == nil {
			scan.manifest = manifest
		}
		if s.logger != nil {
			s.logger.DebugContext(ctx, "collision radar scan finished", "projectID", projectID, "root", scan.root, "pass", pass.name, "elapsed", time.Since(scan.started), "gitCommandsByRoot", gitCommands.snapshot(), "error", err)
		}
		return manifest, err
	})
	if err != nil {
		return projectOverlapNoticeReconcileState{}, err
	}
	for _, scan := range scans.bySession {
		if !scan.inactive || !scan.valid {
			continue
		}
		deadline := scan.started.Add(projectOverlapColdInterval)
		if scans.nextCold.IsZero() || deadline.Before(scans.nextCold) {
			scans.nextCold = deadline
		}
	}

	deliveryStarted := time.Now()
	state, err := s.reconcileProjectOverlapNoticesLocked(ctx, store, result)
	if s.logger != nil {
		s.logger.DebugContext(ctx, "collision radar pass finished", "projectID", projectID, "pass", pass.name, "roots", len(active), "overlaps", len(result.Overlaps), "scanElapsed", deliveryStarted.Sub(scanStarted), "reconcileElapsed", time.Since(deliveryStarted), "error", err)
	}
	state.coverageUncertain = len(result.UnavailableSessionIDs) > 0
	return state, err
}

type overlapGitCommands struct {
	mu     sync.Mutex
	byRoot map[string]int
}

func (c *overlapGitCommands) record(root string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byRoot == nil {
		c.byRoot = make(map[string]int)
	}
	c.byRoot[root]++
}

func (c *overlapGitCommands) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := c.byRoot
	c.byRoot = nil
	return result
}
