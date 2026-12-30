package persistenthost

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

var hostFolderKey = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9._-]*[a-zA-Z0-9_-])?$`)

// Reconcile removes verified ownerless host folders without stopping any process.
func Reconcile(ctx context.Context, dataDir string, protected func(context.Context, string) (bool, error), log *slog.Logger) error {
	root, err := openCleanupHostRoot(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dirs, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dirs.Close() }()
	count := 0
	defer func() {
		if count > 0 {
			log.InfoContext(ctx, "orphan chat host folders removed", "count", count)
		}
	}()
	for ctx.Err() == nil {
		batch, readErr := dirs.ReadDir(128)
		for _, entry := range batch {
			if ctx.Err() != nil {
				return nil
			}
			if !entry.IsDir() || !hostFolderKey.MatchString(entry.Name()) {
				continue
			}
			removed, err := removeHostFolder(ctx, root, entry.Name(), protected, datadirlock.AcquireNamed)
			if err != nil {
				log.WarnContext(ctx, "orphan chat host folder cleanup skipped", "host", entry.Name(), "error", err)
			}
			if removed {
				count++
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
	return nil
}

// RemoveClosedFolder collects a host folder after the caller commits permanent closure.
func RemoveClosedFolder(ctx context.Context, dataDir, sessionID string) error {
	if dataDir == "" || !hostFolderKey.MatchString(sessionID) {
		return nil
	}
	root, err := openCleanupHostRoot(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	_, err = removeHostFolder(ctx, root, sessionID, nil, datadirlock.AcquireNamed)
	return err
}

func openCleanupHostRoot(dataDir string) (*os.Root, error) {
	if !filepath.IsAbs(dataDir) {
		return nil, ErrOwnershipInconclusive
	}
	realData, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(realData, "chat-hosts")
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrOwnershipInconclusive
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	current, err := root.Stat(".")
	if err != nil || !os.SameFile(info, current) {
		_ = root.Close()
		return nil, errors.Join(ErrOwnershipInconclusive, err)
	}
	return root, nil
}

func removeHostFolder(ctx context.Context, root *os.Root, sessionID string, protected func(context.Context, string) (bool, error), acquire hostAdvisoryLockAcquire) (bool, error) {
	info, err := root.Lstat(sessionID)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dataDir := filepath.Dir(root.Name())
	lockDir, lockName, err := hostOwnershipLockPath(dataDir, sessionID)
	if err != nil {
		return false, err
	}
	lock, err := acquire(ctx, lockDir, lockName, 0)
	if errors.Is(err, datadirlock.ErrLocked) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Release() }()
	if _, err := os.Lstat(filepath.Join(lockDir, "queue", lockName)); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	current, err := root.Lstat(sessionID)
	if err != nil || !os.SameFile(info, current) {
		return false, err
	}
	if err := verifyHostFolderEntries(ctx, root, sessionID); err != nil {
		return false, err
	}
	if probeUnpublishedHostWith(dataDir, sessionID, probeLaunchForCleanup) != nil {
		return false, nil
	}
	d, err := readDescriptorOnce(dataDir, sessionID)
	switch {
	case err == nil:
		if !descriptorOwnerGone(dataDir, d) {
			return false, nil
		}
	case !errors.Is(err, os.ErrNotExist):
		return false, err
	}
	if protected != nil {
		keep, err := protected(ctx, sessionID)
		if err != nil || keep {
			return false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := root.RemoveAll(sessionID); err != nil {
		return false, err
	}
	return true, nil
}

func verifyHostFolderEntries(ctx context.Context, root *os.Root, sessionID string) error {
	entries, err := fs.ReadDir(root.FS(), sessionID)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".ownership-lock" && entry.IsDir() {
			if err := checkLegacyOwnershipLock(ctx, root, sessionID); err != nil {
				return err
			}
			continue
		}
		if !entry.Type().IsRegular() || strings.HasPrefix(name, ".host.") || strings.HasPrefix(name, ".forced-end-") || strings.HasPrefix(name, leftoversPrefix) {
			return ErrOwnershipInconclusive
		}
		if strings.HasPrefix(name, launchIntentPrefix) {
			token := strings.TrimPrefix(name, launchIntentPrefix)
			token = strings.TrimSuffix(strings.TrimSuffix(token, launchReadySuffix), launchIntentSuffix)
			if !strings.HasSuffix(name, launchIntentSuffix) || !validLaunchToken(token) {
				return ErrOwnershipInconclusive
			}
		}
	}
	return nil
}

func checkLegacyOwnershipLock(ctx context.Context, root *os.Root, sessionID string) error {
	dir := filepath.Join(sessionID, ".ownership-lock")
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(dir))
	if err != nil || len(entries) == 0 {
		return err
	}
	if len(entries) != 1 || entries[0].Name() != "daemon.lock" || !entries[0].Type().IsRegular() {
		return ErrOwnershipInconclusive
	}
	lock, err := datadirlock.Acquire(ctx, filepath.Join(root.Name(), dir), 0)
	if err != nil {
		return err
	}
	return lock.Release()
}

func probeLaunchForCleanup(dataDir, sessionID, token string) error {
	return probeLaunchTokenWithProbesAndClear(dataDir, sessionID, token, processalive.Exited, currentBootIdentity,
		providerTreeDiesWithHost(), func(string, string, string) {})
}

func descriptorOwnerGone(dataDir string, d Descriptor) bool {
	if d.Version != ProtocolVersion || !processalive.Exited(d.PID) || d.ProviderPID < 0 {
		return false
	}
	switch d.Protocol {
	case ProtocolRaw, ProtocolACP, ProtocolUnreal:
		return descriptorProviderGone(d) && killedHostBlock(dataDir, d.SessionID, d.PID) == nil
	default:
		return false
	}
}

func descriptorProviderGone(d Descriptor) bool {
	if d.ProviderPID == 0 || providerTreeDiesWithHost() {
		return true
	}
	boot, _, _ := strings.Cut(d.ProviderStart, " ")
	current, err := currentBootIdentity()
	return err == nil && priorBootIdentity(boot, current)
}
