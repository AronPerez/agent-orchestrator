package decisionsync_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type legacyWaitExchange struct {
	Protocol     int                        `json:"protocol"`
	HostID       string                     `json:"hostId"`
	MachineLabel string                     `json:"machineLabel,omitempty"`
	Have         map[string]int64           `json:"have"`
	Heads        map[string]json.RawMessage `json:"heads,omitempty"`
	WaitSeconds  int                        `json:"waitSeconds,omitempty"`
}

func TestDecisionWaitRejectsInvalidResponseVersions(t *testing.T) {
	for _, version := range []int{0, 3, 2} {
		t.Run(map[int]string{0: "missing", 3: "future", 2: "missing_state"}[version], func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/identity" {
					_ = json.NewEncoder(w).Encode(map[string]any{"hostId": "h_peer"})
					return
				}
				_ = json.NewEncoder(w).Encode(decisionsync.WireExchangeResponse{Protocol: version, HostID: "h_peer", Have: map[string]int64{}})
			}))
			defer srv.Close()
			remote := decisionsync.NewHTTPClient(nil).Remote(decisionsync.StoredPeer{HostID: "h_peer", URL: srv.URL, Token: "synthetic"})
			_, err := remote.Exchange(context.Background(), decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_local"})
			if err == nil {
				t.Fatal("invalid negotiated response accepted")
			}
		})
	}
}

func TestDecisionWaitLegacyCapabilitySurvivesTransportRecreation(t *testing.T) {
	for _, rejection := range []string{"answer_v1", "DECISION_SYNC_UNSUPPORTED_PROTOCOL", "INVALID_JSON", "DEVICE_REVOKED"} {
		t.Run(rejection, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var mu sync.Mutex
			var protocols []int
			waits := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/identity" {
					_ = json.NewEncoder(w).Encode(map[string]any{"hostId": "h_peer"})
					return
				}
				var req legacyWaitExchange
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&req); err != nil {
					t.Errorf("strict old decoder: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				protocols = append(protocols, req.Protocol)
				if req.WaitSeconds > 0 {
					waits++
				}
				mu.Unlock()
				if req.Protocol == 2 && rejection != "answer_v1" {
					status := 400
					if rejection == "DEVICE_REVOKED" {
						status = 401
					}
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": rejection})
					return
				}
				if req.WaitSeconds > 0 {
					<-r.Context().Done()
					return
				}
				_ = json.NewEncoder(w).Encode(decisionsync.WireExchangeResponse{Protocol: 1, HostID: "h_peer", Have: map[string]int64{}})
			}))
			defer srv.Close()
			local := sqlitetest.MustOpen(t)
			local.SetDecisionWaitAvailable(true)
			if err := local.UpsertDecisionSyncPeer(ctx, domain.DecisionSyncPeer{HostID: "h_peer", Direction: domain.DecisionSyncOutbound, CreatedAt: t0}); err != nil {
				t.Fatal(err)
			}
			client := decisionsync.NewHTTPClient(nil)
			scheduler := decisionsync.NewScheduler(decisionsync.SchedulerDeps{
				Engine: decisionsync.NewEngine(decisionsync.EngineDeps{Ledger: local, HostID: "h_local"}),
				Links:  staticLinks{{HostID: "h_peer", URL: srv.URL, Token: "synthetic"}}, Store: local, Remote: client.Remote,
			})
			done := scheduler.Start(ctx)
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(4 * time.Second):
					t.Fatal("legacy wait did not cancel")
				}
			}()
			if rejection == "INVALID_JSON" || rejection == "DEVICE_REVOKED" {
				waitProofUntil(t, func() bool {
					p, ok, err := local.GetDecisionSyncPeer(ctx, "h_peer")
					return err == nil && ok && p.LastErrorCode != ""
				})
				mu.Lock()
				defer mu.Unlock()
				if len(protocols) != 1 || protocols[0] != 2 {
					t.Fatalf("non-capability rejection retried: %v", protocols)
				}
				return
			}
			waitProofUntil(t, func() bool { mu.Lock(); defer mu.Unlock(); return waits == 1 })
			if _, err := scheduler.SyncNow(ctx, "h_peer"); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			probes := 0
			for _, p := range protocols {
				if p == 2 {
					probes++
				}
			}
			if probes != 1 {
				t.Fatalf("capability was reprobed after transport recreation: %v", protocols)
			}
		})
	}
}

func TestDecisionWaitV1WireShapeAndOwnership(t *testing.T) {
	local, peer := newArchivedWaitStores(t, 4)
	server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_peer"})
	heads, _ := local.DecisionHeads(context.Background())
	for _, protocol := range []int{1, 2} {
		resp, err := server.Exchange(context.Background(), "h_y", decisionsync.ExchangeRequest{Protocol: protocol, HostID: "h_y", Have: heads.Vector(), Heads: heads})
		if err != nil {
			t.Fatal(err)
		}
		wire := decisionsync.WireExchangeResponse{Protocol: resp.Protocol, HostID: resp.HostID, Entries: decisionsync.ToWireEntries(resp.Entries), More: resp.More, Have: resp.Have, ServerTime: resp.ServerTime}
		if protocol == 2 {
			wire.WaitState = &decisionsync.WireWaitState{Epoch: resp.WaitState.Epoch, Revision: resp.WaitState.Revision}
		}
		raw, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		_, present := fields["waitState"]
		if present != (protocol == 2) {
			t.Fatal("v1 metadata leaked")
		}
		if protocol == 1 {
			var old struct {
				Protocol     int                        `json:"protocol"`
				HostID       string                     `json:"hostId"`
				MachineLabel string                     `json:"machineLabel"`
				Entries      []json.RawMessage          `json:"entries"`
				More         bool                       `json:"more"`
				Have         map[string]int64           `json:"have"`
				Heads        map[string]json.RawMessage `json:"heads"`
				ServerTime   time.Time                  `json:"serverTime"`
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&old); err != nil {
				t.Fatal(err)
			}
		}
	}
	peer.SetDecisionWaitAvailable(false)
	resp, err := server.Exchange(context.Background(), "h_y", decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_y", Have: heads.Vector(), Heads: heads})
	if err != nil || resp.Protocol != 1 || resp.WaitState != nil {
		t.Fatalf("lockless capability=%+v %v", resp, err)
	}
	if _, err := server.Exchange(context.Background(), "h_y", decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_impostor"}); !errors.Is(err, decisionsync.ErrPeerIdentityMismatch) {
		t.Fatal("identity boundary changed")
	}
}
