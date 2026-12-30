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
	exited   bool
	reused   bool
	readErr  error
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

func (s *Service) scanProjectOverlaps(ctx context.Context, projectID domain.ProjectID, scans *projectOverlapScans, pass overlapScanPass) (ProjectOverlapResult, error) {
	scans.nextCold = time.Time{}
	project, records, err := s.projectOverlapSessions(ctx, projectID)
	if err != nil {
		return ProjectOverlapResult{}, err
	}
	active := activeOverlapSessions(records)
	previous := scans.bySession
	scans.bySession = make(map[domain.SessionID]*projectOverlapScan, len(active))
	liveRoots, livenessUncertain := s.projectOverlapLiveRoots(ctx, records, pass.rootsBySession)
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
		scan.exited = record.Activity.State == domain.ActivityExited
		scan.inactive = len(roots) > 0 && !pass.degraded && !livenessUncertain && !slices.ContainsFunc(roots, func(root string) bool { return liveRoots[root] })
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
	result, err := collectProjectOverlaps(ctx, projectID, project, active, func(ctx context.Context, record domain.SessionRecord) (WorkspaceManifest, error) {
		scan := scans.bySession[record.ID]
		deadline := scan.started.Add(projectOverlapColdInterval)
		scan.reused = scan.valid && ((scan.inactive && scanStarted.Before(deadline)) || (!scan.inactive && pass.name == "cold"))
		if scan.reused {
			return scan.manifest, nil
		}
		return s.readOverlapScan(ctx, projectID, record.ID, scan, pass.name)
	})
	if err != nil {
		return ProjectOverlapResult{}, err
	}
	result, err = s.revalidateOverlapCandidates(ctx, projectID, project, active, scans, result, pass.name)
	if err != nil {
		return ProjectOverlapResult{}, err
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

	if s.logger != nil {
		s.logger.DebugContext(ctx, "collision radar scan pass finished", "projectID", projectID, "pass", pass.name, "sessions", len(active), "overlaps", len(result.Overlaps), "scanElapsed", time.Since(scanStarted))
	}
	return result, nil
}

func (s *Service) projectOverlapLiveRoots(ctx context.Context, records []domain.SessionRecord, rootsBySession map[domain.SessionID][]string) (map[string]bool, bool) {
	liveRoots := make(map[string]bool, len(records))
	for _, record := range records {
		if record.IsTerminated || s.overlapSessionInactive(record) {
			continue
		}
		owner := record
		if record.BorrowsWorkspace() {
			var err error
			owner, err = s.sessionWorkspaceRecord(ctx, record.ID)
			if err != nil {
				return liveRoots, true
			}
		}
		for _, root := range rootsBySession[owner.ID] {
			liveRoots[root] = true
		}
	}
	return liveRoots, false
}

func (s *Service) readOverlapScan(ctx context.Context, projectID domain.ProjectID, id domain.SessionID, scan *projectOverlapScan, pass string) (WorkspaceManifest, error) {
	var gitCommands overlapGitCommands
	if s.logger != nil {
		ctx = process.ObserveGitCommands(ctx, gitCommands.record)
		s.logger.DebugContext(ctx, "collision radar scan started", "projectID", projectID, "root", scan.root, "pass", pass)
	}
	scan.reused = false
	scan.started = time.Now()
	scan.manifest, scan.readErr = s.ReconcileWorkspaceManifest(ctx, id)
	scan.valid = scan.readErr == nil && !scan.manifest.Degraded
	if s.logger != nil {
		s.logger.DebugContext(ctx, "collision radar scan finished", "projectID", projectID, "root", scan.root, "pass", pass, "elapsed", time.Since(scan.started), "gitCommandsByRoot", gitCommands.snapshot(), "error", scan.readErr)
	}
	return scan.manifest, scan.readErr
}

func (s *Service) revalidateOverlapCandidates(ctx context.Context, projectID domain.ProjectID, project domain.ProjectRecord, active []domain.SessionRecord, scans *projectOverlapScans, result ProjectOverlapResult, pass string) (ProjectOverlapResult, error) {
	var delivered map[projectOverlapNoticeKey]domain.SessionOverlapNotice
	for {
		refresh := make(map[domain.SessionID]bool)
		deferred := make(map[projectOverlapNoticeKey]struct{})
		for _, overlap := range result.Overlaps {
			first, second := overlap.SessionA, overlap.SessionB
			firstScan, secondScan := scans.bySession[first], scans.bySession[second]
			if !firstScan.reused && !secondScan.reused {
				continue
			}
			firstKey := projectOverlapNoticeKey{projectID: projectID, sessionID: first, peerSessionID: second}
			secondKey := projectOverlapNoticeKey{projectID: projectID, sessionID: second, peerSessionID: first}
			if firstScan.exited {
				deferred[firstKey] = struct{}{}
			}
			if secondScan.exited {
				deferred[secondKey] = struct{}{}
			}
			if firstScan.exited && secondScan.exited {
				continue
			}
			if delivered == nil {
				var err error
				delivered, err = s.overlapDeliveries(ctx, projectID)
				if err != nil {
					return ProjectOverlapResult{}, err
				}
			}
			_, firstSent := delivered[firstKey]
			_, secondSent := delivered[secondKey]
			if (!firstScan.exited && !firstSent) || (!secondScan.exited && !secondSent) {
				refresh[first] = firstScan.reused
				refresh[second] = secondScan.reused
			}
		}
		if len(refresh) == 0 {
			result.deferredNotices = deferred
			return result, nil
		}
		// Newly observed paths can introduce another candidate with a cached peer.
		var err error
		result, err = collectProjectOverlaps(ctx, projectID, project, active, func(ctx context.Context, record domain.SessionRecord) (WorkspaceManifest, error) {
			scan := scans.bySession[record.ID]
			if refresh[record.ID] {
				return s.readOverlapScan(ctx, projectID, record.ID, scan, pass+"-validation")
			}
			return scan.manifest, scan.readErr
		})
		if err != nil {
			return ProjectOverlapResult{}, err
		}
	}
}

func (s *Service) overlapDeliveries(ctx context.Context, projectID domain.ProjectID) (map[projectOverlapNoticeKey]domain.SessionOverlapNotice, error) {
	delivered := s.pendingProjectOverlapNotices(projectID)
	store, ok := s.store.(projectOverlapNoticeStore)
	if !ok {
		return delivered, nil
	}
	persisted, err := store.ListProjectSessionOverlapNotices(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, notice := range persisted {
		delivered[projectOverlapNoticeKey{projectID: projectID, sessionID: notice.SessionID, peerSessionID: notice.PeerSessionID}] = notice
	}
	return delivered, nil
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
