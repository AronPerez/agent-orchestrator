// Package a2ui checks the A2UI surfaces agents publish into their chat thread
// before the daemon stores them. A2UI (a2ui.org, protocol v1.0) describes UI as
// JSON: a flat list of components from a catalog the app defines, plus a data
// model. Orchestrator's chat catalog is read-only in this pilot: text, layout,
// tables, statuses and typed links to Orchestrator objects. It has no buttons,
// inputs, functions, URLs or HTML, so a surface can show something but never
// act, and the host, not the agent, resolves every link.
//
// Validate is the host's boundary. It accepts standard v1.0 messages, refuses
// anything outside the catalog with every problem listed for the agent to fix
// in one pass, renames component ids the A2UI SDKs reject (such as
// "pr-status") instead of failing on them, and returns the messages the
// desktop app renders. The renderer checks them again against the same
// catalog.
package a2ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const (
	// ProtocolVersion is the A2UI protocol version every message carries.
	ProtocolVersion = "1.0"
	// CatalogID names Orchestrator's chat catalog. createSurface may name it
	// or leave it out; any other catalog is refused.
	CatalogID = "https://orchestrator.local/catalogs/ao-chat/v1/catalog.json"
	// MaxPayloadBytes caps one published surface.
	MaxPayloadBytes = 128 << 10

	maxComponents   = 300
	maxTableColumns = 10
	maxTableRows    = 200
	maxStringRunes  = 2000
	maxTreeDepth    = 16
	maxValueDepth   = 10
	maxIDRunes      = 64
	maxProblems     = 25
)

// Harness reports whether the pilot is offered to an agent: Claude Code and
// Codex, the two measured writing valid surfaces for this catalog.
func Harness(harness domain.AgentHarness) bool {
	return harness == domain.HarnessClaudeCode || harness == domain.HarnessCodex
}

// ErrInvalid reports a surface the agent must fix before it is published.
var ErrInvalid = errors.New("invalid A2UI surface")

// InvalidError lists every problem found, so one repair can fix them all.
type InvalidError struct {
	Problems []string
}

func (e *InvalidError) Error() string {
	return "the surface is not valid for Orchestrator's A2UI chat catalog:\n- " + strings.Join(e.Problems, "\n- ")
}

func (e *InvalidError) Unwrap() error { return ErrInvalid }

// Surface is a checked surface, ready to store and render.
type Surface struct {
	// SurfaceID is the createSurface id.
	SurfaceID string
	// Messages are the standard A2UI v1.0 messages to render, with ids renamed.
	Messages []json.RawMessage
	// Components lists the catalog components used, sorted.
	Components []string
	// Renamed maps each component id that was not an identifier to its new id.
	Renamed map[string]string
	// Warnings are design notes the agent should heed next time; they do not
	// stop the surface from being published.
	Warnings []string
}

type component = map[string]any

type validator struct {
	problems        []string
	warnings        []string
	finalDefinition bool
	surface         string
	// texts are the literal strings a reader sees, for the design lint.
	texts []textAt
}

type textAt struct{ where, text string }

func (v *validator) fail(format string, args ...any) {
	if len(v.problems) < maxProblems {
		v.problems = append(v.problems, fmt.Sprintf(format, args...))
	} else if len(v.problems) == maxProblems {
		v.problems = append(v.problems, "more problems not listed; fix these first")
	}
}

func (v *validator) warn(format string, args ...any) {
	if len(v.warnings) < maxProblems {
		v.warnings = append(v.warnings, fmt.Sprintf(format, args...))
	} else if len(v.warnings) == maxProblems {
		v.warnings = append(v.warnings, "more warnings not listed; address these first")
	}
}

// Validate checks raw, a JSON array of A2UI v1.0 messages (or one message
// object) for one surface, and returns the surface to publish.
func Validate(raw []byte) (Surface, error) {
	messages, err := decodeMessages(raw)
	if err != nil {
		return Surface{}, err
	}
	v := &validator{}
	lists := v.validateMessages(messages)
	renamed, lastBatch := v.normalizeIDs(lists)
	if lastBatch == nil {
		return Surface{}, &InvalidError{Problems: v.problems}
	}
	comps := v.validateBatches(lists, lastBatch)
	if len(v.problems) > 0 {
		return Surface{}, &InvalidError{Problems: v.problems}
	}
	v.lint(comps)
	return v.buildSurface(messages, renamed, comps)
}

func (v *validator) buildSurface(messages []any, renamed map[string]string, comps map[string]component) (Surface, error) {
	out := Surface{SurfaceID: v.surface, Renamed: renamed, Warnings: v.warnings}
	for _, m := range messages {
		encoded, err := json.Marshal(m)
		if err != nil {
			return Surface{}, fmt.Errorf("encode A2UI message: %w", err)
		}
		out.Messages = append(out.Messages, encoded)
	}
	for _, c := range comps {
		name, _ := c["component"].(string)
		out.Components = append(out.Components, name)
	}
	slices.Sort(out.Components)
	out.Components = slices.Compact(out.Components)
	if len(out.Renamed) == 0 {
		out.Renamed = nil
	}
	return out, nil
}
