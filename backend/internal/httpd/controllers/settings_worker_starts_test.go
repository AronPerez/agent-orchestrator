package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	settingssvc "github.com/aoagents/agent-orchestrator/backend/internal/service/settings"
)

type plainSettingsService struct{ SettingsService }

func (plainSettingsService) Get(context.Context) (settingssvc.Snapshot, error) {
	return settingssvc.Snapshot{}, nil
}

func (plainSettingsService) Offering() settingssvc.Offering { return settingssvc.Offering{} }

func (plainSettingsService) ChatHarnesses([]domain.AgentHarness) []domain.AgentHarness { return nil }

// A client offers the project's worker starts switch only to a service that says this.
func TestSettingsSayTheServiceTakesTheWorkerStartsSetting(t *testing.T) {
	c := &SettingsController{Svc: plainSettingsService{}}
	w := httptest.NewRecorder()
	c.get(w, httptest.NewRequest(http.MethodGet, "/api/v1/settings", nil))
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got["workerStartsSetting"] != true {
		t.Fatalf("status = %d body = %s, want workerStartsSetting true", w.Code, w.Body.String())
	}
}
