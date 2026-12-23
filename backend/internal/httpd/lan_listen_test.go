package httpd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
)

const listenTestSecret = "secret12"

func newListenTestManager(t *testing.T) *LANManager {
	t.Helper()
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ours") })
	st := &authState{}
	st.setHash(mobilebridge.HashPassword(listenTestSecret))
	m := NewLANManager(inner, st, 0, discardLogger(), nil)
	t.Cleanup(func() { _ = m.Stop(context.Background()) })
	return m
}

func startListenTestManager(t *testing.T, m *LANManager, port int) int {
	t.Helper()
	got, err := m.Start(port)
	if err != nil {
		t.Fatalf("Start(%d): %v", port, err)
	}
	return got
}

func loopbackAddress(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

// localHosts is 127.0.0.1 plus every other address of this computer that reaches port.
func localHosts(t *testing.T, port int) []string {
	t.Helper()
	candidates := []string{"::1"}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, ifc := range interfaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if ip, ok := addr.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLinkLocalUnicast() {
				candidates = append(candidates, ip.IP.String())
			}
		}
	}
	hosts := []string{"127.0.0.1"}
	for _, host := range candidates {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), time.Second)
		if err != nil {
			t.Logf("%s does not reach the listener: %v", host, err)
			continue
		}
		_ = conn.Close()
		hosts = append(hosts, host)
	}
	if len(hosts) < 2 {
		t.Fatal("no local address besides 127.0.0.1 reaches the listener")
	}
	return hosts
}

// openConnection makes one request and keeps the connection open.
func openConnection(t *testing.T, host string, port int) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", host, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(conn, "GET /x HTTP/1.1\r\nHost: ao\r\nAuthorization: Bearer %s\r\n\r\n", listenTestSecret); err != nil {
		t.Fatalf("write %s: %v", host, err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("read %s: %v", host, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || string(body) != "ours" {
		t.Fatalf("%s: status=%d body=%q err=%v", host, response.StatusCode, body, err)
	}
	return conn, reader
}

func TestLANManagerMovesWhenTheWantedPortIsTakenOnOneLocalAddress(t *testing.T) {
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	wanted := other.Addr().(*net.TCPAddr).Port

	port := startListenTestManager(t, newListenTestManager(t), wanted)
	if port == wanted {
		t.Fatalf("kept port %d, which another listener holds on 127.0.0.1", wanted)
	}
	openConnection(t, "127.0.0.1", port)
}

func TestLANManagerKeepsTheLoopbackAddressWhileServingAllAddresses(t *testing.T) {
	port := startListenTestManager(t, newListenTestManager(t), 0)

	if ln, err := net.Listen("tcp", loopbackAddress(port)); err == nil {
		_ = ln.Close()
		t.Fatalf("a second listener opened %s while the manager was serving", loopbackAddress(port))
	}
	for _, host := range localHosts(t, port) {
		openConnection(t, host, port)
	}
}

// Also covers the systems that refuse a second socket of our own on the port.
func TestLANManagerKeepsAFreeWantedPortAcrossStarts(t *testing.T) {
	m := newListenTestManager(t)
	wanted := startListenTestManager(t, m, 0)
	for range 5 {
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if port := startListenTestManager(t, m, wanted); port != wanted {
			t.Fatalf("Start(%d) moved to %d", wanted, port)
		}
	}
}

func TestLANManagerStopFreesEveryAddress(t *testing.T) {
	m := newListenTestManager(t)
	port := startListenTestManager(t, m, 0)
	if err := m.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	for _, address := range []string{loopbackAddress(port), net.JoinHostPort("0.0.0.0", strconv.Itoa(port))} {
		ln, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatalf("%s still taken after Stop: %v", address, err)
		}
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLANManagerRotationClosesConnectionsOnEveryAddress(t *testing.T) {
	m := newListenTestManager(t)
	port := startListenTestManager(t, m, 0)
	readers := map[string]*bufio.Reader{}
	for _, host := range localHosts(t, port) {
		_, readers[host] = openConnection(t, host, port)
	}

	m.SetPasswordHash(mobilebridge.HashPassword("changed-secret"))

	for host, reader := range readers {
		_, err := reader.ReadByte()
		var netErr net.Error
		if err == nil || (errors.As(err, &netErr) && netErr.Timeout()) {
			t.Fatalf("connection through %s stayed open: %v", host, err)
		}
	}
}

// fakeSystem stands in for listenTCP, so both kinds of system run everywhere.
type fakeSystem struct {
	mu     sync.Mutex
	shares bool  // 127.0.0.1 and every address can hold one port together
	inUse  error // what this system really answers for a taken address
	refuse func(host string, port int) error
	held   map[string]bool
	ports  int // the last port handed out for port 0
	asked  []string
}

func useFakeSystem(t *testing.T, shares bool) *fakeSystem {
	t.Helper()
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, inUse := net.Listen("tcp", first.Addr().String())
	if inUse == nil {
		_ = second.Close()
		t.Fatal("one address opened twice")
	}
	s := &fakeSystem{shares: shares, inUse: inUse, held: map[string]bool{}, ports: 40000}
	previous := listenTCP
	listenTCP = s.listen
	t.Cleanup(func() { listenTCP = previous })
	return s
}

func (s *fakeSystem) listen(_, address string) (net.Listener, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, err
	}
	s.asked = append(s.asked, address)
	if port == 0 {
		s.ports++
		port = s.ports
	}
	if s.refuse != nil {
		if err := s.refuse(host, port); err != nil {
			return nil, err
		}
	}
	key := net.JoinHostPort(host, strconv.Itoa(port))
	other := "127.0.0.1"
	if host == other {
		other = "0.0.0.0"
	}
	if s.held[key] || (!s.shares && s.held[net.JoinHostPort(other, strconv.Itoa(port))]) {
		return nil, s.inUse
	}
	s.held[key] = true
	return &fakeListener{system: s, key: key, port: port, closed: make(chan struct{})}, nil
}

func (s *fakeSystem) assertHeld(t *testing.T, want ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	got := slices.Sorted(maps.Keys(s.held))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("open sockets = %v, want %v", got, want)
	}
}

type fakeListener struct {
	system *fakeSystem
	key    string
	port   int
	once   sync.Once
	closed chan struct{}
}

func (l *fakeListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *fakeListener) Close() error {
	l.once.Do(func() {
		l.system.mu.Lock()
		delete(l.system.held, l.key)
		l.system.mu.Unlock()
		close(l.closed)
	})
	return nil
}

func (l *fakeListener) Addr() net.Addr { return &net.TCPAddr{Port: l.port} }

func pairServed(m *LANManager) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.ln.Listener.(*pairListener)
	return ok
}

const fakeWantedPort = 30000

func TestLANManagerMovesWhenASharingSystemRefusesEitherAddress(t *testing.T) {
	for _, taken := range []string{"127.0.0.1", "0.0.0.0"} {
		t.Run(taken, func(t *testing.T) {
			system := useFakeSystem(t, true)
			system.refuse = func(host string, port int) error {
				if host == taken && port == fakeWantedPort {
					return system.inUse
				}
				return nil
			}
			m := newListenTestManager(t)

			port := startListenTestManager(t, m, fakeWantedPort)

			if port == fakeWantedPort {
				t.Fatalf("kept port %d", port)
			}
			if !pairServed(m) {
				t.Fatal("serving a single socket")
			}
			system.assertHeld(t, loopbackAddress(port), net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
			if err := m.Stop(context.Background()); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			system.assertHeld(t)
		})
	}
}

func TestLANManagerGivesUpRatherThanServeASingleSocket(t *testing.T) {
	system := useFakeSystem(t, true)
	// The two probes take 40001 and 40002; every free port after them is refused.
	refusedFreePorts := 0
	system.refuse = func(host string, port int) error {
		if port == fakeWantedPort && host == "127.0.0.1" {
			return system.inUse
		}
		if host == "0.0.0.0" && port > 40002 {
			refusedFreePorts++
			return system.inUse
		}
		return nil
	}
	m := newListenTestManager(t)

	if port, err := m.Start(fakeWantedPort); err == nil {
		t.Fatalf("Start served port %d", port)
	}
	if refusedFreePorts != freePortTries || m.Running() {
		t.Fatalf("free ports tried = %d, running = %v", refusedFreePorts, m.Running())
	}
	system.assertHeld(t)
}

func TestLANManagerKeepsTheWantedPortWhereOneSocketCoversEveryAddress(t *testing.T) {
	system := useFakeSystem(t, false)
	m := newListenTestManager(t)
	for range 5 {
		if port := startListenTestManager(t, m, fakeWantedPort); port != fakeWantedPort {
			t.Fatalf("Start moved to %d", port)
		}
		if pairServed(m) {
			t.Fatal("serving a pair")
		}
		system.assertHeld(t, net.JoinHostPort("0.0.0.0", strconv.Itoa(fakeWantedPort)))
		if err := m.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	}
}

func TestSystemSharesPorts(t *testing.T) {
	t.Run("opens both", func(t *testing.T) {
		system := useFakeSystem(t, true)
		if !systemSharesPorts() {
			t.Fatal("got false")
		}
		system.assertHeld(t)
	})
	t.Run("in use on three ports", func(t *testing.T) {
		system := useFakeSystem(t, false)
		if systemSharesPorts() {
			t.Fatal("got true")
		}
		want := []string{
			"127.0.0.1:0", "0.0.0.0:40001",
			"127.0.0.1:0", "0.0.0.0:40002",
			"127.0.0.1:0", "0.0.0.0:40003",
		}
		if !slices.Equal(system.asked, want) {
			t.Fatalf("asked %v", system.asked)
		}
		system.assertHeld(t)
	})
	for _, refused := range []string{"127.0.0.1", "0.0.0.0"} {
		t.Run("another answer for "+refused, func(t *testing.T) {
			system := useFakeSystem(t, false)
			system.refuse = func(host string, _ int) error {
				if host == refused {
					return errors.New("no answer")
				}
				return nil
			}
			if !systemSharesPorts() {
				t.Fatal("got false")
			}
			system.assertHeld(t)
		})
	}
}

// Real sockets on different ports, so this runs on systems that never pair.
func TestPairListenerAcceptsFromBothAndClosesBoth(t *testing.T) {
	var sockets [2]net.Listener
	for i := range sockets {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sockets[i] = ln
	}
	pair := newPairListener(sockets[0], sockets[1])
	defer func() { _ = pair.Close() }()
	for _, socket := range sockets {
		client, err := net.DialTimeout("tcp", socket.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		server, err := pair.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if server.LocalAddr().String() != socket.Addr().String() {
			t.Fatalf("accepted on %s, dialed %s", server.LocalAddr(), socket.Addr())
		}
		_ = server.Close()
		_ = client.Close()
	}
	if err := pair.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := pair.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept after Close: %v", err)
	}
	for _, socket := range sockets {
		ln, err := net.Listen("tcp", socket.Addr().String())
		if err != nil {
			t.Fatalf("still taken after Close: %v", err)
		}
		_ = ln.Close()
	}
}
