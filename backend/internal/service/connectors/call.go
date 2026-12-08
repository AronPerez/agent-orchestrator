package connectors

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ErrPresetNotConnected means no switched-on, signed-in connector of that kind exists.
var ErrPresetNotConnected = errors.New("connector is not connected")

// CallPreset runs one tool on the user's connector of a preset kind, such as
// "linear", for a project, and returns its text. It uses only a connector that
// project's sessions would be given. It is for the daemon's own reads: callers
// name only tools that change nothing, because the connector's sign-in may
// allow writes.
func (s *Service) CallPreset(ctx context.Context, projectID, presetID, tool string, args map[string]any) (string, error) {
	rec, err := s.presetRecord(projectID, presetID)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var refused atomic.Bool
	session, err := mcp.NewClient(&mcp.Implementation{Name: "orchestrator", Version: "1"}, nil).Connect(ctx, s.httpTransport(&rec, &refused), nil)
	if err != nil {
		return "", callError(err, rec.URL, refused.Load())
	}
	defer func() { _ = session.Close() }()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", callError(err, rec.URL, refused.Load())
	}
	var text strings.Builder
	for _, content := range result.Content {
		if part, ok := content.(*mcp.TextContent); ok {
			text.WriteString(part.Text)
		}
	}
	if result.IsError {
		return "", errors.New("connector tool " + tool + " failed")
	}
	return text.String(), nil
}

// presetRecord picks the switched-on HTTP connector of a preset kind: the
// project's own, else one for every project, never another project's.
func (s *Service) presetRecord(projectID, presetID string) (record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return record{}, err
	}
	var global *record
	for i := range s.records {
		rec := &s.records[i]
		if rec.PresetID != presetID || !rec.Enabled || rec.Transport != TransportHTTP {
			continue
		}
		switch rec.ProjectID {
		case "":
			global = rec
		case projectID:
			return *rec, nil
		}
	}
	if global != nil {
		return *global, nil
	}
	return record{}, ErrPresetNotConnected
}

func callError(err error, url string, refused bool) error {
	if refused {
		return ErrPresetNotConnected
	}
	// The raw error may quote the address, which can carry a key.
	return errors.New("connector request failed: " + safeError(err, url))
}
