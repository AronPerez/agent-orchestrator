package skillassets

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/a2ui"
)

// The A2UI guide's example is what agents copy, so it must publish as it is,
// with no renamed ids or design notes.
func TestA2UIGuideExampleIsValid(t *testing.T) {
	body, err := files.ReadFile("using-ao/commands/a2ui.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	start := strings.Index(text, "## Example")
	if start < 0 {
		t.Fatal("the guide has no example")
	}
	block := text[start:]
	open := strings.Index(block, "```json\n")
	end := strings.Index(block[open+8:], "```")
	if open < 0 || end < 0 {
		t.Fatal("the example is not a json code block")
	}
	var call struct {
		Title    string          `json:"title"`
		Messages json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(block[open+8:open+8+end]), &call); err != nil {
		t.Fatalf("example is not JSON: %v", err)
	}
	surface, err := a2ui.Validate(call.Messages)
	if err != nil {
		t.Fatalf("example refused: %v", err)
	}
	if call.Title == "" || len(surface.Renamed) > 0 || len(surface.Warnings) > 0 {
		t.Fatalf("example is not clean: title %q, renamed %v, warnings %v", call.Title, surface.Renamed, surface.Warnings)
	}
	// It stays small: the guide is read on demand instead of the ~13k-token
	// generated skill.
	if len(body) > 8<<10 {
		t.Fatalf("the guide is %d bytes; keep it under 8 KiB", len(body))
	}
	for _, want := range []string{"Read-only", "`passed`", "never for passing checks", "letters, digits and `_`", "html_render"} {
		if !strings.Contains(text, want) {
			t.Errorf("guide lacks %q", want)
		}
	}
}
