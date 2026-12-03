package controllers_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
)

type fakeProviderLimits struct{ refreshes []bool }

func (f *fakeProviderLimits) Limits(_ context.Context, refresh bool) []domain.ProviderLimits {
	f.refreshes = append(f.refreshes, refresh)
	at := time.Date(2026, 12, 2, 23, 0, 0, 0, time.UTC)
	reset := at.Add(5 * time.Hour)
	return []domain.ProviderLimits{{
		Harness: domain.HarnessAgy, State: domain.ProviderLimitsOK, FetchedAt: &at, RetryAfter: time.Hour, Stop: true,
		Windows: []domain.AgentAccountLimitWindow{{ID: "gemini-5h", Label: "Gemini · Session (5h)", UsedPercent: 10, ResetsAt: &reset, DurationMinutes: 300}},
	}}
}

func TestUsageAPIReadsProviderLimits(t *testing.T) {
	svc := &fakeProviderLimits{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{UsageProviderLimits: svc}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)

	body, status, _ := doRequest(t, srv, http.MethodGet, "/api/v1/usage/provider-limits", "")
	want := `{"providers":[{"harness":"agy","state":"ok","windows":[{"id":"gemini-5h","label":"Gemini · Session (5h)","usedPercent":10,"resetsAt":"2026-12-03T04:00:00Z","durationMinutes":300}],"fetchedAt":"2026-12-02T23:00:00Z"}]}`
	if status != http.StatusOK || strings.TrimSpace(string(body)) != want {
		t.Fatalf("status = %d body = %s", status, body)
	}
	doRequest(t, srv, http.MethodGet, "/api/v1/usage/provider-limits?refresh=true", "")
	if len(svc.refreshes) != 2 || svc.refreshes[0] || !svc.refreshes[1] {
		t.Fatalf("refreshes = %v", svc.refreshes)
	}
}

func TestUsageAPIProviderLimitsUnavailableWithoutAReader(t *testing.T) {
	srv := newUsageTestServer(t, &fakeUsageSummaryService{})
	if body, status, _ := doRequest(t, srv, http.MethodGet, "/api/v1/usage/provider-limits", ""); status != http.StatusNotImplemented {
		t.Fatalf("status = %d body = %s", status, body)
	}
}
