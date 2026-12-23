package httpd

import (
	"net"
	"sync"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	sharedPortProbes = 3
	freePortTries    = 5
)

// listenTCP is net.Listen; tests replace it to stand in for another system.
var listenTCP = net.Listen

// listenLAN opens what LANManager serves on. On some systems 127.0.0.1:P can be
// held apart from the socket on every address of P. There an every-address
// listener is a pair holding both, and the port is in use unless both open. On
// the other systems one socket covers every address.
func listenLAN(network, address string) (net.Listener, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if host != "0.0.0.0" || !systemSharesPorts() {
		return listenTCP(network, address)
	}
	if portText != "0" {
		return listenPair(portText)
	}
	// The port the system picks for the first socket may be taken for the second.
	var ln net.Listener
	for range freePortTries {
		if ln, err = listenPair("0"); err == nil || !isAddrInUse(err) {
			break
		}
	}
	return ln, err
}

// systemSharesPorts asks whether 127.0.0.1 and every address can hold one port
// at the same time. Only "in use" on every probed port says no; any other answer
// counts as yes, so that both are opened.
func systemSharesPorts() bool {
	// Held until return, so that each probe gets a different port.
	var held []net.Listener
	defer func() {
		for _, ln := range held {
			_ = ln.Close()
		}
	}()
	for range sharedPortProbes {
		local, err := listenTCP("tcp", "127.0.0.1:0")
		if err != nil {
			return true
		}
		held = append(held, local)
		all, err := listenEveryAddressOn(local)
		if err == nil {
			_ = all.Close()
			return true
		}
		if !isAddrInUse(err) {
			return true
		}
	}
	return false
}

// listenPair holds 127.0.0.1 first and then every address on the same port.
func listenPair(portText string) (net.Listener, error) {
	local, err := listenTCP("tcp", net.JoinHostPort("127.0.0.1", portText))
	if err != nil {
		return nil, err
	}
	all, err := listenEveryAddressOn(local)
	if err != nil {
		_ = local.Close()
		return nil, err
	}
	return newPairListener(all, local), nil
}

// listenEveryAddressOn opens every address on the port that local holds.
func listenEveryAddressOn(local net.Listener) (net.Listener, error) {
	_, port, err := net.SplitHostPort(local.Addr().String())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return listenTCP("tcp", net.JoinHostPort("0.0.0.0", port))
}

type acceptResult struct {
	conn net.Conn
	err  error
}

// pairListener serves two sockets as one, so one server and one lanListener
// cover both. Its address is the every-address one.
type pairListener struct {
	net.Listener
	local     net.Listener
	accepted  chan acceptResult
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func newPairListener(all, local net.Listener) *pairListener {
	p := &pairListener{Listener: all, local: local, accepted: make(chan acceptResult), done: make(chan struct{})}
	go p.forward(all)
	go p.forward(local)
	return p
}

// forward hands on every result, errors included, so the server's own retry
// and backoff apply to both sockets.
func (p *pairListener) forward(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		select {
		case p.accepted <- acceptResult{conn, err}:
		case <-p.done:
			if conn != nil {
				_ = conn.Close()
			}
			return
		}
		if errors.Is(err, net.ErrClosed) {
			return
		}
	}
}

func (p *pairListener) Accept() (net.Conn, error) {
	select {
	case result := <-p.accepted:
		return result.conn, result.err
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *pairListener) Close() error {
	p.closeOnce.Do(func() {
		close(p.done)
		p.closeErr = errors.Join(p.Listener.Close(), p.local.Close())
	})
	return p.closeErr
}
