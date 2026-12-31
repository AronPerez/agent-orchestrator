package persistenthost

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// What a forced end has not yet confirmed gone is listed in the chat's host
// folder, so that a restart of this service does not forget it. The boot is
// hashed into the file's name: a list from an earlier boot, which ended all it
// names, is known for one even when it cannot be read.
const leftoversPrefix = "forced-end."
const leftoversDigestBytes = 8

type leftover struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

// HasLeftovers reports whether a forced end of sessionID's chat may have left
// processes running.
func HasLeftovers(dataDir, sessionID string) bool {
	if _, err := hostDir(dataDir, sessionID); err != nil {
		return false // no chat host can be recorded there
	}
	listed, err := readLeftovers(dataDir, sessionID)
	return err != nil || len(listed) > 0
}

// readLeftovers returns what is listed for this boot, and removes the lists of
// earlier ones.
func readLeftovers(dataDir, sessionID string) ([]proctree.Process, error) {
	dir, err := hostDir(dataDir, sessionID)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Errorf("look for what a forced end of %s left: %w", sessionID, err)
	}
	var listed []leftover
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), leftoversPrefix) {
			continue
		}
		current, err := leftoversName()
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, entry.Name())
		if entry.Name() != current {
			_ = os.Remove(path) // nothing it names still runs
			continue
		}
		b, err := os.ReadFile(path) //nolint:gosec // AO-owned path derived from validated session id.
		if err == nil && len(b) > 0 {
			err = json.Unmarshal(b, &listed)
		}
		if err != nil {
			return nil, errors.Errorf("read what a forced end of %s left: %w", sessionID, err)
		}
	}
	tree := make([]proctree.Process, 0, len(listed))
	for _, p := range listed {
		tree = append(tree, proctree.Process{PID: p.PID, Start: p.Start})
	}
	return tree, nil
}

// SaveLeftovers replaces the list for sessionID's chat with tree, whole or not
// at all. An empty tree removes it.
func SaveLeftovers(dataDir, sessionID string, tree []proctree.Process) error {
	dir, err := hostDir(dataDir, sessionID)
	if err != nil {
		return err
	}
	name, err := leftoversName()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if len(tree) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.Errorf("remove the list of ended processes: %w", err)
		}
		return nil
	}
	var listed []leftover
	for _, p := range tree {
		if entry := (leftover{PID: p.PID, Start: p.Start}); !slices.Contains(listed, entry) {
			listed = append(listed, entry)
		}
	}
	b, err := json.Marshal(listed)
	if err != nil {
		return errors.Errorf("encode the processes to end: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.Errorf("make the chat host folder: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".forced-end-*") // readable by the user only
	if err != nil {
		return errors.Errorf("list the processes to end: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(b)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return errors.Errorf("list the processes to end: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return errors.Errorf("list the processes to end: %w", err)
	}
	return nil
}

func leftoversName() (string, error) {
	boot, err := currentBootIdentity()
	if err != nil {
		return "", errors.Errorf("read the boot identity: %w", err)
	}
	sum := sha256.Sum256([]byte(boot))
	return leftoversPrefix + hex.EncodeToString(sum[:leftoversDigestBytes]) + ".json", nil
}

func priorBootLeftoversReceipt(name string) bool {
	digest, hasPrefix := strings.CutPrefix(name, leftoversPrefix)
	digest, hasSuffix := strings.CutSuffix(digest, ".json")
	if !hasPrefix || !hasSuffix || len(digest) != hex.EncodedLen(leftoversDigestBytes) || digest != strings.ToLower(digest) {
		return false
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return false
	}
	current, err := leftoversName()
	return err == nil && name != current
}
