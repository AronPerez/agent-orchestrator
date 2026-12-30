package browserruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"
)

type rowsRecorder struct {
	mu   sync.Mutex
	seen [][]string
}

func (r *rowsRecorder) record(_ net.Conn, rows []string) {
	r.mu.Lock()
	r.seen = append(r.seen, rows)
	r.mu.Unlock()
}

func (r *rowsRecorder) waitFor(t *testing.T, n int) [][]string {
	t.Helper()
	deadline := time.Now().Add(browserRuntimeTestTimeout())
	for {
		r.mu.Lock()
		seen := append([][]string(nil), r.seen...)
		r.mu.Unlock()
		if len(seen) >= n {
			return seen
		}
		if time.Now().After(deadline) {
			t.Fatalf("OnRows calls = %v, want at least %d", seen, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func lentHello(t *testing.T, conn net.Conn, rows []string) (*json.Encoder, *json.Decoder) {
	t.Helper()
	enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
	if err := enc.Encode(wireMessage{Type: "hello", Version: ProtocolVersion, RuntimeID: "lend-test", Rows: rows}); err != nil {
		t.Fatal(err)
	}
	var reply wireMessage
	if err := dec.Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if reply.Type != "hello-ok" {
		t.Fatalf("first frame = %#v, want hello-ok", reply)
	}
	return enc, dec
}

func TestServeConnHelloWithEmptyToken(t *testing.T) {
	broker := New(nil, "")
	rows := &rowsRecorder{}
	broker.OnRows(rows.record)
	server, client := net.Pipe()
	defer client.Close()
	go broker.ServeConn(context.Background(), server)

	lentHello(t, client, []string{"browser"})
	waitConnected(t, broker)
	if got := rows.waitFor(t, 1)[0]; !reflect.DeepEqual(got, []string{"browser"}) {
		t.Fatalf("OnRows = %v, want [browser]", got)
	}
}

func TestRowsMessageCallsOnRows(t *testing.T) {
	broker := New(nil, "")
	rows := &rowsRecorder{}
	broker.OnRows(rows.record)
	server, client := net.Pipe()
	defer client.Close()
	go broker.ServeConn(context.Background(), server)

	enc, _ := lentHello(t, client, []string{"browser", "screen"})
	if err := enc.Encode(map[string]any{"type": "rows", "rows": []string{}}); err != nil {
		t.Fatal(err)
	}
	if got := rows.waitFor(t, 2)[1]; len(got) != 0 {
		t.Fatalf("second OnRows = %v, want empty", got)
	}
}

func TestServeConnReplacesPreviousConn(t *testing.T) {
	broker := New(nil, "")
	firstServer, firstClient := net.Pipe()
	defer firstClient.Close()
	go broker.ServeConn(context.Background(), firstServer)
	_, firstDec := lentHello(t, firstClient, []string{"browser"})
	waitConnected(t, broker) // hello-ok is sent before the connection registers

	secondServer, secondClient := net.Pipe()
	defer secondClient.Close()
	go broker.ServeConn(context.Background(), secondServer)
	secondEnc, secondDec := lentHello(t, secondClient, []string{"browser"})
	go func() {
		for {
			var ping wireMessage
			if secondDec.Decode(&ping) != nil {
				return
			}
			if ping.Type == "ping" {
				_ = secondEnc.Encode(wireMessage{Type: "pong"})
			}
		}
	}()

	var msg wireMessage
	for {
		err := firstDec.Decode(&msg)
		if err == nil {
			continue
		}
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("first conn read err = %v, want EOF", err)
		}
		break
	}
	if !broker.Status().Connected {
		t.Fatal("broker lost the replacement connection")
	}
}

type pauseHelloConn struct {
	net.Conn
	once    sync.Once
	written chan struct{}
	release chan struct{}
}

type pipeListener struct {
	connections chan net.Conn
	closed      chan struct{}
	once        sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.connections:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "synthetic", Net: "unix"} }

func TestListenerOrdersAcceptedConnectionsBeforeHandlers(t *testing.T) {
	broker := New(nil, "")
	listener := &pipeListener{connections: make(chan net.Conn), closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstServer, firstClient := net.Pipe()
	defer firstClient.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	broker.SetPeerVerifier(func(conn net.Conn) error {
		if conn == firstServer {
			close(entered)
			<-release
		}
		return nil
	})
	go func() { _ = broker.Serve(ctx, listener) }()
	listener.connections <- firstServer
	<-entered
	newServer, newClient := net.Pipe()
	defer newClient.Close()
	listener.connections <- newServer
	newEnc, _ := lentHello(t, newClient, nil)
	waitConnected(t, broker)
	releaseOnce.Do(func() { close(release) })
	_, oldDec := lentHello(t, firstClient, nil)
	_ = firstClient.SetReadDeadline(time.Now().Add(browserRuntimeTestTimeout()))
	var reply wireMessage
	if err := oldDec.Decode(&reply); err == nil {
		t.Fatalf("older connection remained open: %+v", reply)
	}
	broker.mu.Lock()
	current := broker.local
	broker.mu.Unlock()
	if current == nil || current.conn != newServer {
		t.Fatal("older accepted connection displaced the newer peer")
	}
	if err := newEnc.Encode(wireMessage{Type: "rows", Rows: []string{"connected"}}); err != nil {
		t.Fatalf("newer peer disconnected: %v", err)
	}
}

func (c *pauseHelloConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.once.Do(func() {
		close(c.written)
		<-c.release
	})
	return n, err
}

func TestDelayedOlderRegistrationKeepsNewerPeer(t *testing.T) {
	broker := New(nil, "")
	rows := make(chan net.Conn, 3)
	broker.OnRows(func(conn net.Conn, _ []string) { rows <- conn })
	oldPipe, oldClient := net.Pipe()
	defer oldClient.Close()
	oldServer := &pauseHelloConn{Conn: oldPipe, written: make(chan struct{}), release: make(chan struct{})}
	defer func() {
		select {
		case <-oldServer.release:
		default:
			close(oldServer.release)
		}
	}()
	go broker.ServeConn(context.Background(), oldServer)
	_, oldDec := lentHello(t, oldClient, []string{"old"})
	<-oldServer.written

	newServer, newClient := net.Pipe()
	defer newClient.Close()
	go broker.ServeConn(context.Background(), newServer)
	newEnc, _ := lentHello(t, newClient, []string{"new"})
	<-rows
	close(oldServer.release)

	oldDone := make(chan error, 1)
	go func() { var msg wireMessage; oldDone <- oldDec.Decode(&msg) }()
	select {
	case <-oldDone:
	case <-rows:
	case <-time.After(browserRuntimeTestTimeout()):
		t.Fatal("older connection neither closed nor registered")
	}
	broker.mu.Lock()
	current := broker.local
	broker.mu.Unlock()
	if current == nil || current.conn != newServer {
		t.Fatal("older connection displaced the newer peer")
	}
	if err := newEnc.Encode(wireMessage{Type: "rows", Rows: []string{"still-connected"}}); err != nil {
		t.Fatalf("newer peer is not connected: %v", err)
	}
	if got := <-rows; got != newServer {
		t.Fatal("rows did not come from the newer peer")
	}
}

func TestDelayedRemoteRegistrationKeepsIndependentPeer(t *testing.T) {
	broker := New(nil, "")
	pipe, client := net.Pipe()
	defer client.Close()
	old := &pauseHelloConn{Conn: pipe, written: make(chan struct{}), release: make(chan struct{})}
	defer func() {
		select {
		case <-old.release:
		default:
			close(old.release)
		}
	}()
	go broker.ServeRemoteConn(context.Background(), old)
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	if err := enc.Encode(wireMessage{Type: "hello", Version: ProtocolVersion, RuntimeID: "first-remote"}); err != nil {
		t.Fatal(err)
	}
	var reply wireMessage
	if err := dec.Decode(&reply); err != nil || reply.Type != "hello-ok" {
		t.Fatalf("hello = %+v, %v", reply, err)
	}
	<-old.written
	newer := newRoutingPeer(t, broker, true, "second-remote", "sample-session")
	close(old.release)
	deadline := time.NewTimer(browserRuntimeTestTimeout())
	defer deadline.Stop()
	for {
		broker.mu.Lock()
		first, second, changed := broker.peers["first-remote"], broker.peers["second-remote"], broker.connectionChanged
		broker.mu.Unlock()
		if first != nil && first.conn == old && second != nil {
			break
		}
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatal("independent remote peers were not both published")
		}
	}
	finishRouting(t, newer, executeRouting(t, broker, "sample-session"))
	if err := enc.Encode(wireMessage{Type: "rows", Rows: []string{"connected"}}); err != nil {
		t.Fatalf("first remote disconnected: %v", err)
	}
}

func TestExclusiveLatePublicationReportsBusy(t *testing.T) {
	for _, tc := range []struct {
		name        string
		coordinated bool
	}{
		{name: "default"},
		{name: "coordinated", coordinated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := New(nil, "")
			broker.SetExclusive(true)
			called := make(chan struct{}, 2)
			if tc.coordinated {
				broker.OnPublish(func(_ net.Conn, publish func() bool) bool {
					called <- struct{}{}
					return publish()
				})
			}
			pipe, first := net.Pipe()
			defer first.Close()
			old := &pauseHelloConn{Conn: pipe, written: make(chan struct{}), release: make(chan struct{})}
			defer func() {
				select {
				case <-old.release:
				default:
					close(old.release)
				}
			}()
			go broker.ServeConn(context.Background(), old)
			_, oldDec := lentHello(t, first, nil)
			<-old.written
			newServer, newClient := net.Pipe()
			defer newClient.Close()
			go broker.ServeConn(context.Background(), newServer)
			newEnc, _ := lentHello(t, newClient, nil)
			waitConnected(t, broker)
			close(old.release)
			var reply wireMessage
			if err := oldDec.Decode(&reply); err != nil || reply.Type != "rejected" || reply.Error == nil || reply.Error.Code != "BROWSER_RUNTIME_BUSY" {
				t.Fatalf("late reply = %+v, %v; want busy rejection", reply, err)
			}
			if err := newEnc.Encode(wireMessage{Type: "rows", Rows: []string{"connected"}}); err != nil {
				t.Fatalf("newer peer disconnected: %v", err)
			}
			if tc.coordinated && len(called) != 2 {
				t.Fatalf("publication callback called %d times, want 2", len(called))
			}
		})
	}
}

func TestDetachStopsCommandsWithoutClosingTheConnection(t *testing.T) {
	broker := New(nil, "")
	server, client := net.Pipe()
	defer client.Close()
	go broker.ServeConn(context.Background(), server)
	_, dec := lentHello(t, client, []string{"screen"})
	waitConnected(t, broker)

	broker.Detach(server)
	if broker.Status().Connected {
		t.Fatal("still connected after Detach")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := broker.Execute(ctx, "s1", "snapshot", nil); err == nil {
		t.Fatal("Execute succeeded with no connection")
	}
	_ = client.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	var msg wireMessage
	err := dec.Decode(&msg)
	if err == nil {
		t.Fatalf("detached connection received %+v", msg)
	}
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("detached connection read err = %v; want it still open", err)
	}
}

func TestQueuedCommandIsNotWrittenAfterDetach(t *testing.T) {
	broker := New(nil, "")
	server, client := net.Pipe()
	defer client.Close()
	go broker.ServeConn(context.Background(), server)
	_, dec := lentHello(t, client, []string{"screen"})
	waitConnected(t, broker)
	commands := make(chan wireMessage, 4)
	go func() {
		for {
			var msg wireMessage
			if dec.Decode(&msg) != nil {
				return
			}
			if msg.Type == "command" {
				commands <- msg
			}
		}
	}()

	broker.mu.Lock()
	peer := broker.local
	broker.mu.Unlock()
	<-peer.writeGate
	done := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		_, err := broker.executeOnPeer(context.Background(), peer, "s1", "click", nil, true)
		done <- err
	}()
	<-started
	detached := make(chan struct{})
	go func() {
		broker.Detach(server)
		close(detached)
	}()
	for deadline := time.Now().Add(5 * time.Second); broker.Status().Connected; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Detach never took the connection out of dispatch")
		}
	}
	peer.writeGate <- struct{}{}
	<-detached
	if err := <-done; !errors.Is(err, ErrUnavailable) && !errors.Is(err, errPeerChanged) {
		t.Fatalf("Execute = %v; want ErrUnavailable", err)
	}
	select {
	case msg := <-commands:
		t.Fatalf("detached connection received %+v", msg)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestDetachWaitsForAnInterruptedWrite(t *testing.T) {
	broker := New(nil, "")
	server, client := net.Pipe()
	defer client.Close()
	go broker.ServeConn(context.Background(), server)
	lentHello(t, client, []string{"screen"})
	waitConnected(t, broker)
	broker.mu.Lock()
	peer := broker.local
	broker.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		_, err := broker.Execute(context.Background(), "s1", "click", nil)
		done <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		peer.ioMu.Lock()
		writing := peer.writing
		peer.ioMu.Unlock()
		if writing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command never started writing")
		}
	}
	started := time.Now()
	broker.Detach(server)
	if waited := time.Since(started); waited > 2*time.Second {
		t.Fatalf("Detach waited %v for a stuck write", waited)
	}
	if err := <-done; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Execute = %v; want ErrUnavailable", err)
	}
}

type pausedDeadlineConn struct {
	net.Conn
	once    sync.Once
	paused  chan struct{}
	release chan struct{}
}

func (c *pausedDeadlineConn) SetWriteDeadline(t time.Time) error {
	if time.Until(t) > time.Second {
		c.once.Do(func() {
			close(c.paused)
			<-c.release
		})
	}
	return c.Conn.SetWriteDeadline(t)
}

func TestDetachDuringWriteSetupStillInterruptsTheWrite(t *testing.T) {
	broker := New(nil, "")
	pipe, client := net.Pipe()
	defer client.Close()
	server := &pausedDeadlineConn{Conn: pipe, paused: make(chan struct{}), release: make(chan struct{})}
	go broker.ServeConn(context.Background(), server)
	lentHello(t, client, []string{"screen"})
	waitConnected(t, broker)

	done := make(chan error, 1)
	go func() {
		_, err := broker.Execute(context.Background(), "s1", "click", nil)
		done <- err
	}()
	<-server.paused
	detached := make(chan time.Duration, 1)
	go func() {
		started := time.Now()
		broker.Detach(server)
		detached <- time.Since(started)
	}()
	time.Sleep(100 * time.Millisecond)
	close(server.release)
	select {
	case <-detached:
	case <-time.After(2 * time.Second):
		t.Fatal("Detach waited for the full write deadline")
	}
	if err := <-done; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Execute = %v; want ErrUnavailable", err)
	}
}
