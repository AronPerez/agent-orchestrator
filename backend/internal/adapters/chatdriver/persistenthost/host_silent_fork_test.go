//go:build !windows

package persistenthost

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// Only a host that runs and says nothing is silent. Its label changes no text: a
// worker's Resume shows it.
func TestConnectLabelsOnlyASilentHost(t *testing.T) {
	answers := func(line string) func(net.Conn) {
		return func(conn net.Conn) {
			_, _ = bufio.NewReader(conn).ReadBytes('\n')
			_, _ = conn.Write([]byte(line))
			_ = conn.Close()
		}
	}
	for name, tc := range map[string]struct {
		host     func(net.Conn)
		closed   bool
		givesUp  bool
		patience time.Duration
		want     bool
		text     string
	}{
		"takes the connection and says nothing": {host: func(net.Conn) {}, want: true, text: "chat host ownership is inconclusive: context deadline exceeded"},
		"takes no connection":                   {closed: true, want: true, text: "connection refused"},
		"the caller gives up":                   {host: func(net.Conn) {}, givesUp: true, text: "context canceled"},
		"the caller's time is up":               {host: func(net.Conn) {}, patience: 200 * time.Millisecond, text: "context deadline exceeded"},
		"refuses the token":                     {host: answers(`{"error":"` + ErrUnauthorized.Error() + `"}` + "\n"), text: ErrUnauthorized.Error()},
		"hangs up":                              {host: answers(""), text: "EOF"},
		"talks nonsense":                        {host: answers("nonsense\n"), text: "invalid character"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.patience > 0 {
				ctx, cancel = context.WithTimeout(ctx, tc.patience)
				defer cancel()
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			if tc.closed {
				_ = listener.Close()
			} else {
				go func() {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					t.Cleanup(func() { _ = conn.Close() })
					if tc.givesUp {
						cancel()
					}
					tc.host(conn)
				}()
			}
			dataDir := t.TempDir()
			if err := writeDescriptor(dataDir, Descriptor{
				Version: ProtocolVersion, SessionID: "chat", Address: listener.Addr().String(), Token: "token", PID: os.Getpid(),
			}); err != nil {
				t.Fatal(err)
			}
			_, err = ConnectOrStart(ctx, Config{SessionID: "chat", DataDir: dataDir, Workdir: dataDir, ReconnectOnly: true})
			if !errors.Is(err, ErrOwnershipInconclusive) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("ConnectOrStart = %v, want ownership inconclusive: %s", err, tc.text)
			}
			if got := errors.Is(err, ports.ErrChatHostSilent); got != tc.want {
				t.Errorf("silent = %v, want %v (%v)", got, tc.want, err)
			}
		})
	}
}

func TestLabelRestartRequiredKeepsTheRuleAndTheText(t *testing.T) {
	unclean := &RestartRequiredError{Err: errors.New("killed on this boot")}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"only an unclean end":       {errors.Join(ports.ErrChatRecoveryInconclusive, unclean), true},
		"joined to another failure": {errors.Join(unclean, errors.New("disk full")), false},
		"another failure":           {errors.New("disk full"), false},
	} {
		got := LabelRestartRequired(tc.err)
		if errors.Is(got, ports.ErrChatRestartRequired) != tc.want || got.Error() != tc.err.Error() || !errors.Is(got, tc.err) {
			t.Errorf("%s: LabelRestartRequired = %v, want the label %v and the same error", name, got, tc.want)
		}
	}
	if got := LabelRestartRequired(nil); got != nil {
		t.Errorf("LabelRestartRequired(nil) = %v", got)
	}
}
