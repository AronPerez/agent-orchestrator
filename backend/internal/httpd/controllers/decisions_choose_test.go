package controllers_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func (f *fakeDecisionService) ChooseMode(domain.DecisionCall) string {
	if f.choose == "" {
		return domain.DecisionChooseOne
	}
	return f.choose
}

func TestDecisionsAPI_RaiseAndAnswerCarrySeveralOptions(t *testing.T) {
	svc := &fakeDecisionService{}
	srv := newDecisionServer(t, svc)
	raise := strings.TrimSuffix(raiseDecisionBody, "}") + `,"choose":"several"}`
	if body, status := decisionRequest(t, srv, http.MethodPost, "/api/v1/decisions", raise, "w-1"); status != http.StatusCreated || svc.raise.Choose != "several" {
		t.Fatalf("raise status=%d choose=%q body=%s", status, svc.raise.Choose, body)
	}
	body, status := decisionRequest(t, srv, http.MethodPost, "/api/v1/decisions/dec_1/answer", `{"choice":"several","options":[1,2]}`, "")
	if status != http.StatusOK || svc.answer.Choice != "several" || !slices.Equal(svc.answer.Options, []int{1, 2}) {
		t.Fatalf("answer status=%d input=%+v body=%s", status, svc.answer, body)
	}
}

// An older app or phone shows chosenLabel and marks the option in "option", so
// a several-option answer names every one there and marks none.
func TestDecisionsAPI_SeveralOptionAnswerNamesEveryOneForOlderReaders(t *testing.T) {
	call := sampleDecisionCall()
	call.State, call.StandingKind = domain.DecisionStateInProgress, domain.DecisionKindAnswered
	call.Choice, call.ChosenOptions = domain.DecisionChoiceSeveral, []int{1, 2}
	svc := &fakeDecisionService{call: &call}
	body, status := decisionRequest(t, newDecisionServer(t, svc), http.MethodPost, "/api/v1/decisions", raiseDecisionBody, "w-1")
	if status != http.StatusCreated {
		t.Fatalf("status=%d body=%s", status, body)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"choice": `"several"`, "chosenOptions": `[1,2]`,
		"chosenLabel": `"OAuth client credentials; Per-tenant API keys"`, "option": "", "choose": "",
	} {
		if string(got[key]) != want {
			t.Errorf("%s = %s, want %s", key, got[key], want)
		}
	}
}

func TestDecisionsAPI_SaysWhenACallCanTakeSeveral(t *testing.T) {
	for _, mode := range []string{domain.DecisionChooseAny, domain.DecisionChooseSeveral} {
		svc := &fakeDecisionService{choose: mode}
		body, status := decisionRequest(t, newDecisionServer(t, svc), http.MethodGet, "/api/v1/decisions/dec_1", "", "")
		if status != http.StatusOK || !strings.Contains(string(body), `"choose":"`+mode+`"`) {
			t.Fatalf("mode %q: status=%d body=%s", mode, status, body)
		}
	}
}

func TestDecisionsAPI_HistoryNamesEveryPick(t *testing.T) {
	svc := &fakeDecisionService{entries: []domain.DecisionEntry{{
		ID: "dent_2", Origin: "h_a", CallID: "dec_1", Kind: domain.DecisionKindAnswered,
		Payload: json.RawMessage(`{"choice":"several","options":[1,2]}`),
	}}}
	body, status := decisionRequest(t, newDecisionServer(t, svc), http.MethodGet, "/api/v1/decisions/dec_1", "", "")
	if status != http.StatusOK || !strings.Contains(string(body), `"choice":"several","options":[1,2]`) {
		t.Fatalf("status=%d body=%s", status, body)
	}
}
