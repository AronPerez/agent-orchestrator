package controllers_test

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync/ledgertest"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestDecisionWaitControllerWireAndReset(t *testing.T) {
	store := sqlitetest.MustOpen(t)
	store.SetDecisionWaitAvailable(true)
	entry := ledgertest.ReceivedRun("h_origin", 1, 1, "dec_synthetic")[0]
	if _, err := store.ApplyDecisionEntries(t.Context(), "h_source", []domain.DecisionEntry{entry}, syncAt); err != nil {
		t.Fatal(err)
	}
	server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: store, HostID: "h_server"})
	router := chi.NewRouter()
	router.Route("/api/v1", (&controllers.DecisionSyncController{Svc: server}).Register)
	f := &syncFixture{router: router}
	credential := syncCredential("h_peer")
	for _, protocol := range []int{1, 2} {
		body := mustJSONBody(t, controllers.DecisionSyncExchangeRequest{Protocol: protocol, HostID: "h_peer", Have: map[string]int64{}})
		rec, decoded := f.do(t, http.MethodPost, "/api/v1/decision-sync/exchange", &credential, body)
		if rec.Code != 200 || decoded["protocol"] != float64(protocol) {
			t.Fatalf("response=%d %s", rec.Code, rec.Body)
		}
		_, present := decoded["waitState"]
		if present != (protocol == 2) {
			t.Fatal("v1 response added wait metadata")
		}
		if protocol == 2 {
			state := decoded["waitState"].(map[string]any)
			after := &controllers.DecisionSyncWaitState{Epoch: state["epoch"].(string), Revision: int64(state["revision"].(float64)), After: map[string]controllers.DecisionSyncWaitCheckpoint{"h_origin": {Base: 0, Seq: 1, ID: entry.ID}}}
			req := controllers.DecisionSyncExchangeRequest{Protocol: 2, HostID: "h_peer", Have: map[string]int64{}, WaitAfter: after}
			rec, _ = f.do(t, http.MethodPost, "/api/v1/decision-sync/exchange", &credential, mustJSONBody(t, req))
			if rec.Code != 200 {
				t.Fatal(rec.Body.String())
			}
			if _, err := store.CheckDecisionHeads(t.Context(), "h_source", domain.DecisionHeads{"h_origin": {Seq: 1, ID: "dent_conflicting"}}, syncAt); err != nil {
				t.Fatal(err)
			}
			rec, decoded = f.do(t, http.MethodPost, "/api/v1/decision-sync/exchange", &credential, mustJSONBody(t, req))
			if rec.Code != 409 || decoded["code"] != "DECISION_SYNC_WAIT_RESET" {
				t.Fatalf("reset=%d %s", rec.Code, rec.Body)
			}
			after.After["h_origin"] = controllers.DecisionSyncWaitCheckpoint{Base: -1, Seq: 1, ID: entry.ID}
			rec, decoded = f.do(t, http.MethodPost, "/api/v1/decision-sync/exchange", &credential, mustJSONBody(t, req))
			if rec.Code != 400 || decoded["code"] != "DECISION_SYNC_WAIT_INVALID" {
				t.Fatalf("invalid=%d %s", rec.Code, rec.Body)
			}
		}
	}
}
