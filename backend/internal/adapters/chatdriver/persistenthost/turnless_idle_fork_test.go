package persistenthost

import (
	"bufio"
	"bytes"
	"context"
	"net"
	"os"
	"testing"
	"time"
)

const turnlessIdleFrame = `{"jsonrpc":"2.0","method":"_claude/sdkMessage","params":{"sessionId":"acp-session-live","message":{"type":"system","subtype":"session_state_changed","state":"idle"}}}`

// Claude Code says once that work it did outside a prompt is over. The next
// controller has to hear it when no controller was attached at that moment.
func TestACPHostReplaysAnIdleReportedWhileDetached(t *testing.T) {
	dataDir := t.TempDir()
	cfg := Config{
		SessionID: "acp-idle", DataDir: dataDir, Workdir: t.TempDir(), Protocol: ProtocolACP,
		Env:  append(os.Environ(), "AO_CHAT_HOST_PROVIDER_HELPER=1", "AO_CHAT_HOST_ACP_HELPER=1"),
		Argv: []string{os.Args[0], "-test.run=TestProviderHelper"},
	}
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), cfg) }()
	d := awaitDescriptor(t, dataDir, cfg.SessionID)
	first, err := attach(context.Background(), d, false)
	if err != nil {
		t.Fatal(err)
	}
	sendFrame(t, first, `{"jsonrpc":"2.0","method":"stop-turnless-work-later"}`)
	_ = first.Stdin.Close()

	second := awaitAttach(t, d)
	if first.StartedAt.IsZero() || !second.StartedAt.Equal(first.StartedAt) {
		t.Fatalf("agent start = %v, then %v after reconnect, want one start time", first.StartedAt, second.StartedAt)
	}
	_ = second.Stdin.(net.Conn).SetReadDeadline(time.Now().Add(5 * time.Second))
	if replayed := readFrame(t, bufio.NewReader(second.Stdout)); !bytes.Equal(bytes.TrimSpace(replayed), []byte(turnlessIdleFrame)) {
		t.Fatalf("frame after reconnect = %s, want the idle", replayed)
	}
	_ = second.Stdin.Close()
	if err := Shutdown(context.Background(), dataDir, cfg.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
