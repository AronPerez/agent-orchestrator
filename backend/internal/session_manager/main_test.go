package sessionmanager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/testenv"
)

// TestMain also resolves the temp root once so t.TempDir() fixtures are
// canonical. On macOS the default TMPDIR is under the /var -> /private/var
// symlink, and import fixtures compare paths the code canonicalizes.
func TestMain(m *testing.M) {
	// The test binary is also the chat host of the tests that kill a real one.
	if len(os.Args) > 1 && os.Args[1] == "chat-host" {
		if err := persistenthost.RunCommand(context.Background(), os.Args[2:]); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if code, handled := runPerplexityTestProcess(os.Args); handled {
		os.Exit(code)
	}
	testenv.ClearSession()
	if dir, err := filepath.EvalSymlinks(os.TempDir()); err == nil {
		_ = os.Setenv("TMPDIR", dir)
	}
	os.Exit(m.Run())
}
