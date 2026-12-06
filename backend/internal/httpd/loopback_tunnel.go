package httpd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/daemonmeta"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
)

const loopbackTunnelPath = "/api/v1/loopback-tunnel"

const (
	loopbackRefusedHeader = "X-AO-Loopback-Refused"
	loopbackDialTimeout   = 5 * time.Second
	// loopbackDaemonProbeTimeout bounds the check that a target port is not
	// another Orchestrator daemon.
	loopbackDaemonProbeTimeout = 2 * time.Second
)

func (m *LANManager) serveLoopbackTunnel(w http.ResponseWriter, r *http.Request) {
	if requestscope.CredentialFrom(r.Context()).Kind == requestscope.CredentialAgent {
		writeGrantRefused(w, r, &access.Refusal{Reason: access.ReasonCatalog, Message: "an agent token cannot open a tunnel to this machine's local ports: it is not a catalog action"})
		return
	}
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil || port < 1 || port > 65535 || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "a WebSocket upgrade with port 1-65535 is required", http.StatusBadRequest)
		return
	}
	if m.isOwnPort(port) {
		refuseLoopback(w, fmt.Sprintf("Port %d is this Orchestrator daemon's own port.", port))
		return
	}
	// Another Orchestrator daemon on this computer (a second instance, or a
	// lab daemon) serves loopback-only control routes such as /shutdown
	// without credentials, and a tunnelled request reaches it from loopback.
	if loopbackIsOrchestratorDaemon(r.Context(), port) {
		refuseLoopback(w, fmt.Sprintf("Port %d is another Orchestrator daemon.", port))
		return
	}
	upstream, err := dialLoopback(r.Context(), port)
	if err != nil {
		refuseLoopback(w, fmt.Sprintf("Nothing accepted a connection on loopback port %d.", port))
		return
	}
	defer func() { _ = upstream.Close() }()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	client := websocket.NetConn(r.Context(), ws, websocket.MessageBinary)
	defer func() { _ = client.Close() }()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(client, upstream); done <- struct{}{} }()
	go func() { _, _ = io.Copy(upstream, client); done <- struct{}{} }()
	<-done
}

func refuseLoopback(w http.ResponseWriter, message string) {
	w.Header().Set(loopbackRefusedHeader, "1")
	http.Error(w, message, http.StatusForbidden)
}

func dialLoopback(ctx context.Context, port int) (net.Conn, error) {
	dialer := net.Dialer{Timeout: loopbackDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		conn, err = dialer.DialContext(ctx, "tcp", net.JoinHostPort("::1", strconv.Itoa(port)))
	}
	return conn, err
}

// SetDaemonPort names the daemon's API port, which no tunnel may reach.
func (m *LANManager) SetDaemonPort(port int) { m.daemonPort.Store(int64(port)) }

func (m *LANManager) isOwnPort(port int) bool {
	return int64(port) == m.daemonPort.Load() || port == m.BoundPort()
}

// loopbackIsOrchestratorDaemon reports whether an Orchestrator daemon answers
// /healthz on the loopback port. Anything that does not answer as one, such as
// a dev server or a non-HTTP service, may be tunnelled.
func loopbackIsOrchestratorDaemon(ctx context.Context, port int) bool {
	ctx, cancel := context.WithTimeout(ctx, loopbackDaemonProbeTimeout)
	defer cancel()
	client := http.Client{
		Transport: &http.Transport{
			DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dialLoopback(ctx, port) },
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(port))+"/healthz", http.NoBody)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	var health struct {
		Service string `json:"service"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health); err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	return health.Service == daemonmeta.ServiceName
}
