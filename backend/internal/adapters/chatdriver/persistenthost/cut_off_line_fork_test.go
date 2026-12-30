package persistenthost

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"testing"
)

// A service that ends while it writes leaves the start of a line. The agent must
// not get it: the next service's first line would become the rest of it.
func TestHostDropsALineItsServiceDidNotFinish(t *testing.T) {
	for name, env := range map[string][]string{
		string(ProtocolACP): {"AO_CHAT_HOST_PROVIDER_HELPER=1", "AO_CHAT_HOST_ACP_HELPER=1"},
		"raw":               {"AO_CHAT_HOST_PROVIDER_HELPER=1"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{
				SessionID: "cut-off", DataDir: t.TempDir(), Workdir: t.TempDir(),
				Env: append(os.Environ(), env...), Argv: []string{os.Args[0], "-test.run=TestProviderHelper"},
			}
			if name == string(ProtocolACP) {
				cfg.Protocol = ProtocolACP
			}
			done := make(chan error, 1)
			go func() { done <- Run(context.Background(), cfg) }()
			d := awaitDescriptor(t, cfg.DataDir, cfg.SessionID)
			t.Cleanup(func() {
				_ = Shutdown(context.Background(), cfg.DataDir, cfg.SessionID)
				<-done
			})

			first := awaitAttach(t, d)
			if _, err := io.WriteString(first.Stdin, `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"prompt":[{"type":"te`); err != nil {
				t.Fatal(err)
			}
			_ = first.Stdin.Close()

			second := awaitAttach(t, d)
			defer func() { _ = second.Stdin.Close() }()
			if second.ACPState != nil && second.ACPState.ActivePrompt {
				t.Fatal("the host took a line without its end for a prompt")
			}
			sendFrame(t, second, `{"jsonrpc":"2.0","id":2,"method":"pid"}`)
			sendFrame(t, second, `{"jsonrpc":"2.0","id":3,"method":"pid"}`)
			if got := readFrame(t, bufio.NewReader(second.Stdout)); !bytes.Contains(got, []byte(`"id":2`)) {
				t.Fatalf("the agent answered %s first, want the first line of the next service", got)
			}
		})
	}
}
