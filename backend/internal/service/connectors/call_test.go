package connectors

import (
	"context"
	"errors"
	"testing"
)

func linearConnector(t *testing.T, url string) (*Service, string) {
	t.Helper()
	svc := New(t.TempDir(), testBaseURL)
	created, err := svc.Create(context.Background(), Input{Name: "Linear", PresetID: "linear", Transport: TransportHTTP, URL: url})
	if err != nil {
		t.Fatal(err)
	}
	return svc, created.ID
}

func TestCallPresetRunsOneTool(t *testing.T) {
	fake := newFakeServer(t, false)
	svc, id := linearConnector(t, fake.URL+"/mcp")

	got, err := svc.CallPreset(context.Background(), "", "linear", "echo", map[string]any{"text": "hi"})
	if err != nil || got != "hi" {
		t.Fatalf("CallPreset = %q, %v", got, err)
	}
	if _, err := svc.CallPreset(context.Background(), "", "notion", "echo", nil); !errors.Is(err, ErrPresetNotConnected) {
		t.Fatalf("unknown preset = %v, want not connected", err)
	}
	if _, err := svc.SetEnabled(context.Background(), id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CallPreset(context.Background(), "", "linear", "echo", map[string]any{"text": "hi"}); !errors.Is(err, ErrPresetNotConnected) {
		t.Fatalf("switched-off connector = %v, want not connected", err)
	}
}

func TestCallPresetSaysWhenSignInIsNeeded(t *testing.T) {
	fake := newFakeServer(t, true)
	svc, _ := linearConnector(t, fake.URL+"/mcp")

	if _, err := svc.CallPreset(context.Background(), "", "linear", "echo", map[string]any{"text": "hi"}); !errors.Is(err, ErrPresetNotConnected) {
		t.Fatalf("signed-out connector = %v, want not connected", err)
	}
}

// A connector scoped to one project is never used for another.
func TestCallPresetStaysInTheAskingProject(t *testing.T) {
	fake := newFakeServer(t, false)
	svc := New(t.TempDir(), testBaseURL)
	add := func(key, project string) {
		t.Helper()
		if _, err := svc.Create(context.Background(), Input{Name: key, Key: key, PresetID: "linear", ProjectID: project, Transport: TransportHTTP, URL: fake.URL + "/mcp"}); err != nil {
			t.Fatal(err)
		}
	}
	picked := func(project string) string {
		rec, err := svc.presetRecord(project, "linear")
		if errors.Is(err, ErrPresetNotConnected) {
			return "none"
		}
		if err != nil {
			t.Fatal(err)
		}
		return rec.Key
	}
	add("for-a", "a")
	if got := []string{picked("a"), picked("b"), picked("")}; got[0] != "for-a" || got[1] != "none" || got[2] != "none" {
		t.Fatalf("with only project a's connector = %v", got)
	}
	add("everyone", "")
	add("for-b", "b")
	if got := []string{picked("a"), picked("b"), picked("c"), picked("")}; got[0] != "for-a" || got[1] != "for-b" || got[2] != "everyone" || got[3] != "everyone" {
		t.Fatalf("picks = %v", got)
	}
}
