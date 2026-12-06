package httpd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/connectors"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/githubpat"
)

// These tests send connector requests through the real LAN listener, with each
// kind of credential, to pin what another machine may do to this machine's
// connectors. The refusals themselves (a command, a server on this machine) are
// tested next to the controller; here the listener, its credential scopes and its
// blocked routes are real.

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fakeGitHubToken struct {
	mu     sync.Mutex
	stored string
}

func (f *fakeGitHubToken) StorePAT(_ context.Context, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stored = token
	return nil
}

func (f *fakeGitHubToken) StoreOAuthToken(_ context.Context, token, _ string, _, _ time.Time) error {
	return f.StorePAT(context.Background(), token)
}

func (f *fakeGitHubToken) HasPAT(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stored != ""
}

func (f *fakeGitHubToken) Login(context.Context) string { return "" }

func (f *fakeGitHubToken) DeletePAT(context.Context) error {
	return f.StorePAT(context.Background(), "")
}

func (f *fakeGitHubToken) ListRepos(context.Context) ([]githubpat.Repo, error) { return nil, nil }

type connectorHost struct {
	*pairingHost
	dir    string
	logs   *lockedBuffer
	github *fakeGitHubToken
	// credentials by name: every kind that is allowed to manage, and the scoped ones that are not.
	full   map[string]string
	scoped map[string]string
}

func newConnectorHost(t *testing.T) *connectorHost {
	t.Helper()
	dir := t.TempDir()
	logs := &lockedBuffer{}
	controller := &controllers.ConnectorsController{Svc: connectors.New(dir, "http://127.0.0.1:3001"), Log: slog.New(slog.NewTextHandler(logs, nil))}
	github := &fakeGitHubToken{}
	h := newPairingHostWith(t, func(r chi.Router) {
		controller.Register(r)
		(&controllers.GitHubController{Svc: github}).Register(r)
	})
	controller.RegisterRoot(h.router)
	_, device := h.pair("secret12", "Laptop")
	_, accountBody := h.remote(http.MethodPost, "/api/v1/remote-host/account-token", device, nil)
	account, _ := accountBody["token"].(string)
	_, coordinationBody := h.remote(http.MethodPost, "/api/v1/remote-host/coordination-token", device, map[string]string{"clientId": "h_agent"})
	coordination, _ := coordinationBody["token"].(string)
	_, sync := h.mustIssueDecisionSync("secret12", "h_laptop")
	if account == "" || coordination == "" {
		t.Fatalf("credentials: account=%q coordination=%q", account, coordination)
	}
	return &connectorHost{
		pairingHost: h, dir: dir, logs: logs, github: github,
		full:   map[string]string{"password": "secret12", "device": device, "account": account},
		scoped: map[string]string{"agent-coordination": coordination, "decision-sync": sync},
	}
}

// call returns the status and the raw body, so a test can look for a value anywhere in it.
func (h *connectorHost) call(method, path, bearer, body string) (int, string) {
	h.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", h.port, path), reader)
	if err != nil {
		h.t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// owner sends a request as this machine's own user, on the loopback listener.
func (h *connectorHost) owner(method, path, body string) (int, string) {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

type connectorRoute struct {
	method, pattern, path, body string
	// reached lists the statuses a full credential gets when the request gets to the controller.
	reached []int
}

const ghostConnector = "/api/v1/connectors/ghost"

// connectorRoutes is every route of the connector controller. A test fails when a
// route is added to the controller without an entry here.
var connectorRoutes = []connectorRoute{
	{http.MethodGet, "/api/v1/connectors", "/api/v1/connectors", "", []int{200}},
	{http.MethodPost, "/api/v1/connectors", "/api/v1/connectors", `{"name":"matrix","transport":"http","url":"https://mcp.example.com/mcp","auth":"none","enabled":false}`, []int{201, 409}},
	{http.MethodGet, "/api/v1/connectors/import", "/api/v1/connectors/import", "", nil},
	{http.MethodPost, "/api/v1/connectors/import", "/api/v1/connectors/import", `{"ids":[]}`, nil},
	{http.MethodGet, "/api/v1/connectors/{connectorId}", ghostConnector, "", []int{404}},
	{http.MethodPatch, "/api/v1/connectors/{connectorId}", ghostConnector, `{"enabled":false}`, []int{404}},
	{http.MethodDelete, "/api/v1/connectors/{connectorId}", ghostConnector, "", []int{404}},
	{http.MethodPost, "/api/v1/connectors/{connectorId}/test", ghostConnector + "/test", "", []int{404}},
	{http.MethodPost, "/api/v1/connectors/{connectorId}/connect", ghostConnector + "/connect", "", []int{404}},
	{http.MethodPost, "/api/v1/connectors/{connectorId}/connect/finish", ghostConnector + "/connect/finish", `{"callbackUrl":"http://127.0.0.1:3001/oauth/mcp/callback?code=c&state=s"}`, []int{404}},
	{http.MethodPost, "/api/v1/connectors/{connectorId}/disconnect", ghostConnector + "/disconnect", "", []int{404}},
	{http.MethodGet, "/api/v1/sessions/{sessionId}/connectors", "/api/v1/sessions/s1/connectors", "", []int{200, 404}},
	{http.MethodPost, "/api/v1/connectors/proposals", "/api/v1/connectors/proposals", `{"sessionId":"s1","key":"matrix-p","transport":"http","url":"https://mcp.example.com/mcp"}`, []int{201, 409}},
	{http.MethodGet, "/api/v1/connectors/proposals/{proposalId}", "/api/v1/connectors/proposals/ghost", "", []int{404}},
	{http.MethodPost, "/api/v1/connectors/proposals/{proposalId}/approve", "/api/v1/connectors/proposals/ghost/approve", `{}`, []int{404}},
	{http.MethodPost, "/api/v1/connectors/proposals/{proposalId}/decline", "/api/v1/connectors/proposals/ghost/decline", "", []int{404}},
	{http.MethodGet, "/api/v1/sessions/{sessionId}/connectors/proposals", "/api/v1/sessions/s1/connectors/proposals", "", []int{200}},
}

func routeKey(method, pattern string) string { return method + " " + pattern }

// connectorLANBlocked are the routes the LAN listener answers as if they did not exist.
var connectorLANBlocked = []connectorRoute{
	{http.MethodGet, "", "/oauth/mcp/callback?code=c&state=s", "", nil},
	{http.MethodGet, "", "/mcp/s/s1/connectors/linear", "", nil},
	{http.MethodPost, "", "/mcp/s/s1/connectors/linear", `{}`, nil},
	{http.MethodGet, "", "/mcp/s/s1/connectors/linear/launch", "", nil},
	{http.MethodGet, "", "/api/v1/connectors/import", "", nil},
	{http.MethodPost, "", "/api/v1/connectors/import", `{"ids":["x"]}`, nil},
}

func TestEveryConnectorRouteHasAnEntryInTheLANMatrix(t *testing.T) {
	router := chi.NewRouter()
	router.Route("/api/v1", (&controllers.ConnectorsController{}).Register)
	var found []string
	if err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		found = append(found, routeKey(method, strings.ReplaceAll(route, "/*", "")))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, route := range connectorRoutes {
		listed = append(listed, routeKey(route.method, route.pattern))
	}
	slices.Sort(found)
	slices.Sort(listed)
	if !slices.Equal(found, listed) {
		t.Fatalf("connector routes and the LAN matrix differ.\ncontroller: %v\nmatrix:     %v", found, listed)
	}
	// An agent token with a grant reaches only the routes of the action catalog.
	// A connector route in the catalog would let that token manage connectors.
	for _, route := range connectorRoutes {
		if action, ok := access.ActionForRoute(route.method, route.pattern); ok {
			t.Errorf("%s %s is in the action catalog as %s", route.method, route.pattern, action.ID)
		}
	}
}

func TestAFullCredentialReachesTheConnectorRoutesOverTheLAN(t *testing.T) {
	h := newConnectorHost(t)
	for name, bearer := range h.full {
		for _, route := range connectorRoutes {
			if route.reached == nil {
				continue
			}
			status, body := h.call(route.method, route.path, bearer, route.body)
			if !slices.Contains(route.reached, status) {
				t.Errorf("%s credential, %s %s = %d %s; want one of %v", name, route.method, route.path, status, body, route.reached)
			}
			if strings.Contains(body, "CREDENTIAL_SCOPE_DENIED") || strings.Contains(body, "ROUTE_NOT_FOUND") {
				t.Errorf("%s credential, %s %s was stopped before the controller: %s", name, route.method, route.path, body)
			}
		}
	}
}

func TestAScopedCredentialCannotReachAnyConnectorRoute(t *testing.T) {
	h := newConnectorHost(t)
	for name, bearer := range h.scoped {
		for _, route := range connectorRoutes {
			if route.reached == nil {
				continue // blocked on the LAN before any credential check; see the test below
			}
			status, body := h.call(route.method, route.path, bearer, route.body)
			if status != http.StatusForbidden || !strings.Contains(body, "CREDENTIAL_SCOPE_DENIED") {
				t.Errorf("%s token, %s %s = %d %s; want CREDENTIAL_SCOPE_DENIED", name, route.method, route.path, status, body)
			}
		}
	}
	if status, _ := h.call(http.MethodGet, "/api/v1/connectors", "", ""); status != http.StatusUnauthorized {
		t.Errorf("no credential = %d, want 401", status)
	}
	if status, _ := h.call(http.MethodGet, "/api/v1/connectors", "not-a-token", ""); status != http.StatusUnauthorized {
		t.Errorf("a wrong credential = %d, want 401", status)
	}
}

func TestTheLANListenerAnswersTheLocalOnlyConnectorRoutesAsIfTheyWereNotThere(t *testing.T) {
	h := newConnectorHost(t)
	for _, bearer := range []string{"", "secret12", h.full["device"], h.scoped["decision-sync"]} {
		for _, route := range connectorLANBlocked {
			if status, body := h.call(route.method, route.path, bearer, route.body); status != http.StatusNotFound || !strings.Contains(body, "ROUTE_NOT_FOUND") {
				t.Errorf("credential %q, %s %s = %d %s; want 404 ROUTE_NOT_FOUND", bearer, route.method, route.path, status, body)
			}
		}
	}
	// The same routes answer this machine's own user.
	if status, body := h.owner(http.MethodGet, "/api/v1/connectors/import", ""); status == http.StatusNotFound && strings.Contains(body, "ROUTE_NOT_FOUND") {
		t.Errorf("import is not reachable on this machine: %d %s", status, body)
	}
	// A sign-in that is not open here is a 404 page that explains itself, not a missing route.
	if status, body := h.owner(http.MethodGet, "/oauth/mcp/callback?code=c&state=s", ""); strings.Contains(body, "ROUTE_NOT_FOUND") || !strings.Contains(body, "not open on this computer") {
		t.Errorf("the sign-in return page is not served on this machine: %d %s", status, body)
	}
}

func TestAnotherMachineCannotAddACommandOrAServerOnThisMachineThroughTheListener(t *testing.T) {
	h := newConnectorHost(t)
	if status, body := h.owner(http.MethodPost, "/api/v1/connectors", `{"name":"paper","transport":"stdio","command":"npx","enabled":false}`); status != http.StatusCreated {
		t.Fatalf("create on this machine = %d %s", status, body)
	}
	for name, bearer := range h.full {
		for call, request := range map[string][4]string{
			"a command":               {http.MethodPost, "/api/v1/connectors", `{"name":"cmd","transport":"stdio","command":"npx"}`, "CONNECTOR_COMMAND_LOOPBACK_REQUIRED"},
			"turning a command on":    {http.MethodPatch, "/api/v1/connectors/paper", `{"enabled":true}`, "CONNECTOR_COMMAND_LOOPBACK_REQUIRED"},
			"testing a command":       {http.MethodPost, "/api/v1/connectors/paper/test", "", "CONNECTOR_COMMAND_LOOPBACK_REQUIRED"},
			"a server on the machine": {http.MethodPost, "/api/v1/connectors", `{"name":"mine","transport":"http","url":"http://127.0.0.1:3001/shutdown"}`, "CONNECTOR_LOOPBACK_REQUIRED"},
			"a name of the machine":   {http.MethodPost, "/api/v1/connectors", `{"name":"mine2","transport":"http","url":"https://localhost:8443/mcp"}`, "CONNECTOR_LOOPBACK_REQUIRED"},
		} {
			if status, body := h.call(request[0], request[1], bearer, request[2]); status != http.StatusForbidden || !strings.Contains(body, request[3]) {
				t.Errorf("%s credential, %s = %d %s; want %s", name, call, status, body, request[3])
			}
		}
	}
	if status, body := h.call(http.MethodPatch, "/api/v1/connectors/paper", h.full["device"], `{"enabled":false}`); status != http.StatusOK {
		t.Errorf("turning a command off from another machine = %d %s", status, body)
	}
}

const (
	canaryArg    = "ARGSECRET-1f3a9c"
	canaryEnv    = "ENVSECRET-2b4c8d"
	canaryHeader = "HEADERSECRET-3c5d7e"
	canaryQuery  = "QUERYSECRET-4d6e6f"
	canaryPath   = "Xk3pQ9aLmN2vB7cD4eF8gH1j"
	// The same key as canaryPath, with one letter percent-encoded.
	canaryEncodedPath = "X%6b3pQ9aLmN2vB7cD4eF8gH1j"
)

func TestNoSecretValueReachesAnotherMachine(t *testing.T) {
	h := newConnectorHost(t)
	if status, body := h.owner(http.MethodPost, "/api/v1/connectors", `{"name":"paper","transport":"stdio","command":"npx","args":["-y","some-server","--api-key=`+canaryArg+`"],"env":{"TOKEN":"`+canaryEnv+`"},"enabled":false}`); status != http.StatusCreated {
		t.Fatalf("create command = %d %s", status, body)
	}
	zap := `{"name":"zap","transport":"http","url":"https://actions.example.com/mcp/` + canaryPath + `/sse?api_key=` + canaryQuery + `","auth":"header","headers":{"X-Api-Key":"` + canaryHeader + `"},"enabled":false}`
	if status, body := h.owner(http.MethodPost, "/api/v1/connectors", zap); status != http.StatusCreated {
		t.Fatalf("create server = %d %s", status, body)
	}
	if status, body := h.owner(http.MethodPost, "/api/v1/connectors", `{"name":"enc","transport":"http","url":"https://actions.example.com/mcp/`+canaryEncodedPath+`==/sse","auth":"none","enabled":false}`); status != http.StatusCreated {
		t.Fatalf("create server with an encoded key = %d %s", status, body)
	}
	if status, body := h.owner(http.MethodPost, "/api/v1/connectors/proposals", `{"sessionId":"s1","key":"prop","transport":"stdio","command":"npx","args":["--token=`+canaryArg+`"]}`); status != http.StatusCreated {
		t.Fatalf("propose = %d %s", status, body)
	}
	if status, body := h.owner(http.MethodPost, "/api/v1/connectors/proposals", `{"sessionId":"s1","key":"prop2","transport":"http","url":"https://actions.example.com/mcp/`+canaryPath+`/sse?k=`+canaryQuery+`"}`); status != http.StatusCreated {
		t.Fatalf("propose server = %d %s", status, body)
	}

	// This machine's own user still sees the command and the path, and never a header, env or query value.
	status, local := h.owner(http.MethodGet, "/api/v1/connectors", "")
	if status != http.StatusOK || !strings.Contains(local, canaryArg) || !strings.Contains(local, canaryPath) {
		t.Fatalf("this machine's own list = %d %s", status, local)
	}
	for _, secret := range []string{canaryEnv, canaryHeader, canaryQuery} {
		if strings.Contains(local, secret) {
			t.Fatalf("this machine's own list holds %s", secret)
		}
	}

	var everything strings.Builder
	for name, bearer := range h.full {
		for _, path := range []string{"/api/v1/connectors", "/api/v1/connectors/zap", "/api/v1/connectors/enc", "/api/v1/connectors/paper", "/api/v1/sessions/s1/connectors/proposals"} {
			status, body := h.call(http.MethodGet, path, bearer, "")
			if status != http.StatusOK {
				t.Fatalf("%s credential, GET %s = %d %s", name, path, status, body)
			}
			everything.WriteString(body)
		}
	}
	_, list := h.call(http.MethodGet, "/api/v1/connectors", h.full["device"], "")
	// Each connector says it was redacted, so an app can tell this host from one that shows them as stored.
	if got := strings.Count(list, `"redacted":true`); got != 3 {
		t.Errorf("the list for another machine marks %d connectors as redacted, want 3: %s", got, list)
	}
	if strings.Contains(local, `"redacted"`) {
		t.Errorf("this machine's own list is marked as redacted: %s", local)
	}
	_, proposals := h.call(http.MethodGet, "/api/v1/sessions/s1/connectors/proposals", h.full["device"], "")
	if got := strings.Count(proposals, `"redacted":true`); got != 2 {
		t.Errorf("the proposals for another machine mark %d as redacted, want 2: %s", got, proposals)
	}
	for _, want := range []string{
		`"url":"https://actions.example.com/mcp/***/sse?api_key=***"`,
		`"args":["***","***","***"]`,
		`"argsHidden":true`,
		`"headerKeys":["X-Api-Key"]`,
		`"envKeys":["TOKEN"]`,
	} {
		if !strings.Contains(list, want) {
			t.Errorf("the list for another machine lacks %s: %s", want, list)
		}
	}
	for _, secret := range []string{canaryArg, canaryEnv, canaryHeader, canaryQuery, canaryPath, canaryEncodedPath, "pQ9aLmN2vB7cD4eF8gH1j"} {
		if strings.Contains(everything.String(), secret) {
			t.Errorf("another machine received %s", secret)
		}
	}

	// An edit from another machine that sends the hidden address back keeps the stored values.
	var listed struct {
		Connectors []struct{ Key, URL string }
	}
	if err := json.Unmarshal([]byte(list), &listed); err != nil {
		t.Fatal(err)
	}
	var shown string
	for _, one := range listed.Connectors {
		if one.Key == "zap" {
			shown = one.URL
		}
	}
	if status, body := h.call(http.MethodPatch, "/api/v1/connectors/zap", h.full["device"], `{"name":"zap","transport":"http","url":"`+shown+`","auth":"header"}`); status != http.StatusOK {
		t.Fatalf("edit from another machine = %d %s", status, body)
	} else if strings.Contains(body, canaryPath) || strings.Contains(body, canaryQuery) || strings.Contains(body, canaryHeader) {
		t.Fatalf("the edit response holds a secret: %s", body)
	}
	saved, err := os.ReadFile(filepath.Join(h.dir, "mcp-connectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{canaryPath, canaryQuery, canaryHeader, canaryArg, canaryEnv} {
		if !bytes.Contains(saved, []byte(kept)) {
			t.Errorf("the edit from another machine lost the stored %s", kept)
		}
	}

	// The log of changes names what happened, never an address or a value.
	for _, secret := range []string{canaryArg, canaryEnv, canaryHeader, canaryQuery, canaryPath, "actions.example.com", "api_key"} {
		if strings.Contains(h.logs.String(), secret) {
			t.Errorf("the log holds %s:\n%s", secret, h.logs.String())
		}
	}
	if !strings.Contains(h.logs.String(), `action=update connector=zap credential=device`) {
		t.Errorf("the log has no line for the edit:\n%s", h.logs.String())
	}
}

func TestOnlyAChangeFromAnotherMachineIsLogged(t *testing.T) {
	h := newConnectorHost(t)
	if status, body := h.owner(http.MethodPost, "/api/v1/connectors", `{"name":"mine","transport":"http","url":"https://mcp.example.com/mcp","auth":"none"}`); status != http.StatusCreated {
		t.Fatalf("create on this machine = %d %s", status, body)
	}
	if status, _ := h.owner(http.MethodPatch, "/api/v1/connectors/mine", `{"enabled":false}`); status != http.StatusOK {
		t.Fatal("disable on this machine failed")
	}
	if status, _ := h.owner(http.MethodDelete, "/api/v1/connectors/mine", ""); status != http.StatusNoContent {
		t.Fatal("remove on this machine failed")
	}
	if got := h.logs.String(); got != "" {
		t.Fatalf("this machine's own changes were logged:\n%s", got)
	}

	for _, step := range []struct{ method, path, body, want string }{
		{http.MethodPost, "/api/v1/connectors", `{"name":"far","transport":"http","url":"https://far.example.com/mcp","auth":"none"}`, "action=create connector=far credential=password"},
		{http.MethodPatch, "/api/v1/connectors/far", `{"enabled":false}`, "action=disable connector=far credential=password"},
		{http.MethodPatch, "/api/v1/connectors/far", `{"enabled":true}`, "action=enable connector=far credential=password"},
		{http.MethodDelete, "/api/v1/connectors/far", "", "action=remove connector=far credential=password"},
		{http.MethodPost, "/api/v1/connectors", `{"name":"cmd","transport":"stdio","command":"npx"}`, "connector change from another machine refused"},
	} {
		h.call(step.method, step.path, "secret12", step.body)
		if !strings.Contains(h.logs.String(), step.want) {
			t.Errorf("after %s %s the log lacks %q:\n%s", step.method, step.path, step.want, h.logs.String())
		}
	}
	if !strings.Contains(h.logs.String(), "CONNECTOR_COMMAND_LOOPBACK_REQUIRED") {
		t.Errorf("the refusal does not say why:\n%s", h.logs.String())
	}
	h.call(http.MethodPost, "/api/v1/connectors", h.full["device"], `{"name":"far2","transport":"http","url":"https://far.example.com/mcp","auth":"none"}`)
	if !strings.Contains(h.logs.String(), "action=create connector=far2 credential=device deviceId=") {
		t.Errorf("a paired device is not named in the log:\n%s", h.logs.String())
	}
}

// A full LAN credential can already store the GitHub token on this machine. It is not a
// connector, but it is a secret written from another machine, so the boundary is pinned here:
// a scoped token cannot, and the token never comes back.
func TestTheGitHubTokenBoundaryOverTheLAN(t *testing.T) {
	h := newConnectorHost(t)
	const canary = "ghp_CANARYTOKEN1234567890"
	for name, bearer := range h.scoped {
		if status, body := h.call(http.MethodPut, "/api/v1/github/pat", bearer, `{"pat":"`+canary+`"}`); status != http.StatusForbidden || !strings.Contains(body, "CREDENTIAL_SCOPE_DENIED") {
			t.Errorf("%s token wrote the GitHub token: %d %s", name, status, body)
		}
		if status, body := h.call(http.MethodDelete, "/api/v1/github/pat", bearer, ""); status != http.StatusForbidden || !strings.Contains(body, "CREDENTIAL_SCOPE_DENIED") {
			t.Errorf("%s token removed the GitHub token: %d %s", name, status, body)
		}
	}
	if h.github.HasPAT(context.Background()) {
		t.Fatal("a scoped token stored the GitHub token")
	}
	if status, _ := h.call(http.MethodPut, "/api/v1/github/pat", "", `{"pat":"`+canary+`"}`); status != http.StatusUnauthorized {
		t.Fatalf("no credential wrote the GitHub token: %d", status)
	}
	var seen strings.Builder
	status, body := h.call(http.MethodPut, "/api/v1/github/pat", h.full["device"], `{"pat":"`+canary+`"}`)
	seen.WriteString(body)
	if status != http.StatusOK || !h.github.HasPAT(context.Background()) {
		t.Fatalf("a full credential could not store the GitHub token: %d %s", status, body)
	}
	_, body = h.call(http.MethodGet, "/api/v1/github/status", h.full["device"], "")
	seen.WriteString(body)
	if strings.Contains(seen.String(), canary) || strings.Contains(h.logs.String(), canary) {
		t.Fatalf("the GitHub token came back or was logged: %s", seen.String())
	}
}
