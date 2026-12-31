package mcpserver

import (
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

func TestStaticFramePageDropsWhatRuns(t *testing.T) {
	page := `<!doctype html><html><head><style>h1{color:red}</style><script>alert(1)</script></head>` +
		`<body onload="x()"><h1 onclick="y()" class="t">Hi</h1><a href="javascript:z()">a</a>` +
		`<iframe srcdoc="<p>x</p>"></iframe><noscript>n</noscript><p>keep</p></body></html>`
	got := staticFramePage(page)
	for _, gone := range []string{"<script", "alert(1)", "onload", "onclick", "javascript:", "<iframe", "<noscript"} {
		if strings.Contains(got, gone) {
			t.Fatalf("%q survived: %s", gone, got)
		}
	}
	for _, kept := range []string{"<style>h1{color:red}</style>", `<h1 class="t">Hi</h1>`, "<p>keep</p>", "<a>a</a>"} {
		if !strings.Contains(got, kept) {
			t.Fatalf("%q missing: %s", kept, got)
		}
	}
}

func TestStaticFramePageKeepsACleanPage(t *testing.T) {
	page := "<!doctype html>\n<p>home</p>"
	if got := staticFramePage(page); got != page {
		t.Fatalf("clean page rewritten: %q", got)
	}
}

func TestMCPListsPRSubscribeOnlyWithBackgroundCI(t *testing.T) {
	t.Setenv(config.EnvBackgroundCI, "")
	t.Setenv("AO_SESSION_ID", "ao-1")
	listed := map[string]bool{}
	for _, tool := range runMCP(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)[0].Result.Tools {
		listed[tool.Name] = true
	}
	if !listed["pr_watch"] || listed["pr_subscribe"] || !listed["pr_subscribe_list"] || !listed["pr_subscribe_cancel"] {
		t.Fatalf("with Background CI off: pr_subscribe=%v pr_subscribe_list=%v pr_subscribe_cancel=%v", listed["pr_subscribe"], listed["pr_subscribe_list"], listed["pr_subscribe_cancel"])
	}
}
