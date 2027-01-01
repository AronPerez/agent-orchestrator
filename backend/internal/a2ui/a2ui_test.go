package a2ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/repofile"
)

// surface builds a one-surface payload from components and an optional data model.
func surface(t *testing.T, components string, extra ...string) []byte {
	t.Helper()
	msgs := `[{"version":"1.0","createSurface":{"surfaceId":"s1","catalogId":"` + CatalogID + `"}},` +
		`{"version":"1.0","updateComponents":{"surfaceId":"s1","components":` + components + `}}`
	for _, e := range extra {
		msgs += "," + e
	}
	return []byte(msgs + "]")
}

func problems(t *testing.T, err error) []string {
	t.Helper()
	var invalid *InvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("want *InvalidError, got %v", err)
	}
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("InvalidError does not wrap ErrInvalid")
	}
	return invalid.Problems
}

func wantProblem(t *testing.T, err error, substr string) {
	t.Helper()
	ps := problems(t, err)
	for _, p := range ps {
		if strings.Contains(p, substr) {
			return
		}
	}
	t.Fatalf("no problem mentions %q; got:\n%s", substr, strings.Join(ps, "\n"))
}

func usesInteractive(t *testing.T, raw []byte) bool {
	t.Helper()
	var msgs []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &msgs); err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		for _, key := range []string{"createSurface", "updateComponents"} {
			var body struct {
				Components []struct {
					Component string `json:"component"`
				} `json:"components"`
			}
			if len(m[key]) == 0 {
				continue
			}
			if err := json.Unmarshal(m[key], &body); err != nil {
				t.Fatal(err)
			}
			for _, c := range body.Components {
				if c.Component == "Button" || c.Component == "ChoiceList" {
					return true
				}
			}
		}
	}
	return false
}

func TestChatCatalogContract(t *testing.T) {
	type schema struct {
		Enum       []string          `json:"enum"`
		Properties map[string]schema `json:"properties"`
		Items      *schema           `json:"items"`
	}
	var catalog struct {
		CatalogID  string            `json:"catalogId"`
		Components map[string]schema `json:"components"`
		Defs       map[string]schema `json:"$defs"`
	}
	raw, err := os.ReadFile(repofile.Path(t, "frontend/src/renderer/components/chat/a2ui/catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.CatalogID != CatalogID {
		t.Errorf("catalog ID = %q, want %q", catalog.CatalogID, CatalogID)
	}
	var names []string
	for name := range catalog.Components {
		names = append(names, name)
	}
	check := func(name string, got, want []string) {
		t.Helper()
		got = slices.Sorted(slices.Values(got))
		want = slices.Sorted(slices.Values(want))
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	check("components", names, catalogComponents)
	for _, c := range []struct {
		name      string
		got, want []string
	}{
		{"Text.variant", catalog.Components["Text"].Properties["variant"].Enum, textVariants},
		{"Column.gap", catalog.Components["Column"].Properties["gap"].Enum, gaps},
		{"Row.gap", catalog.Components["Row"].Properties["gap"].Enum, gaps},
		{"Row.align", catalog.Components["Row"].Properties["align"].Enum, aligns},
		{"Row.justify", catalog.Components["Row"].Properties["justify"].Enum, justifies},
		{"Status.state", catalog.Components["Status"].Properties["state"].Enum, statusStates},
		{"StatusCell.state", catalog.Defs["StatusCell"].Properties["state"].Enum, statusStates},
		{"EntityLink.kind", catalog.Components["EntityLink"].Properties["kind"].Enum, entityKinds},
		{"EntityRef.kind", catalog.Defs["EntityRef"].Properties["kind"].Enum, entityKinds},
		{"AccessibilityAttributes.live", catalog.Defs["AccessibilityAttributes"].Properties["live"].Enum, liveModes},
	} {
		check(c.name, c.got, c.want)
	}
	columns := catalog.Components["Table"].Properties["columns"].Items
	if columns == nil {
		t.Fatal("Table.columns.items missing")
	}
	check("Table.columns.kind", columns.Properties["kind"].Enum, columnKinds)
}

// The 20 replies Claude Code and Codex wrote in the spike: the display-only
// ones publish, and the ones with buttons or choices are refused with the
// read-only rule, not a schema error.
func TestRecordedSpikeReplies(t *testing.T) {
	files, err := filepath.Glob("testdata/replies/*.json")
	if err != nil || len(files) != 20 {
		t.Fatalf("want 20 recorded replies, got %d (%v)", len(files), err)
	}
	var published, refused int
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Validate(raw)
			if usesInteractive(t, raw) {
				refused++
				wantProblem(t, err, "read-only")
				return
			}
			published++
			if err != nil {
				t.Fatalf("display-only reply refused: %v", err)
			}
			if got.SurfaceID == "" || len(got.Messages) == 0 {
				t.Fatalf("empty surface: %+v", got)
			}
		})
	}
	if published < 8 {
		t.Fatalf("only %d display-only replies published; the pilot exists for them", published)
	}
	t.Logf("published %d, refused as interactive %d", published, refused)
}

// Claude's first try at p02 used hyphenated ids, the spike's only failure
// cause. The validator renames them and rewrites every reference.
func TestHyphenatedIDsAreNormalised(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-p02-first-try-hyphen-ids.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Validate(raw)
	if err != nil {
		t.Fatalf("first-try reply refused: %v", err)
	}
	if got.Renamed["ready-row"] != "ready_row" {
		t.Fatalf("Renamed = %v", got.Renamed)
	}
	out, _ := json.Marshal(got.Messages)
	if strings.Contains(string(out), `"ready-row"`) {
		t.Fatalf("a hyphenated id survived: %s", out)
	}
	if !strings.Contains(string(out), `"ready_row"`) {
		t.Fatalf("renamed reference missing: %s", out)
	}
}

func TestRenameAvoidsCollisions(t *testing.T) {
	got, err := Validate(surface(t, `[
		{"id":"root","component":"Column","children":["a-b","a_b","9x"]},
		{"id":"a-b","component":"Text","text":"one"},
		{"id":"a_b","component":"Text","text":"two"},
		{"id":"9x","component":"Text","text":"three"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Renamed["a-b"] != "a_b_2" || got.Renamed["9x"] != "_9x" {
		t.Fatalf("Renamed = %v", got.Renamed)
	}
	t.Run("bounded collisions and references", func(t *testing.T) {
		prefix := strings.Repeat("a", 62)
		ids := []string{prefix + "-b", prefix + ".b", "9" + strings.Repeat("x", 63)}
		for i := 2; i <= 9; i++ {
			ids = append(ids, prefix+"_"+strconv.Itoa(i))
		}
		comps := []component{{"id": "root", "component": "Column", "children": ids}}
		for _, id := range ids {
			comps = append(comps, component{"id": id, "component": "Text", "text": "ok"})
		}
		data, _ := json.Marshal(comps)
		got, err := Validate(surface(t, string(data)))
		if err != nil {
			t.Fatal(err)
		}
		if got.Renamed[ids[0]] != prefix+"_b" || got.Renamed[ids[1]] != prefix[:61]+"_10" || len(got.Renamed[ids[2]]) != 64 {
			t.Fatalf("renames = %v", got.Renamed)
		}
		encoded, _ := json.Marshal(got.Messages)
		again, err := Validate(encoded)
		if err != nil || len(again.Renamed) != 0 || !slices.Equal(got.Warnings, again.Warnings) {
			t.Fatalf("revalidation: %v, %+v", err, again)
		}
	})
	t.Run("undefined child stays undefined", func(t *testing.T) {
		_, err := Validate(surface(t, `[ {"id":"root","component":"Column","children":["a_b"]}, {"id":"a-b","component":"Text","text":"x"} ]`))
		wantProblem(t, err, "not defined")
	})
}

// v1.0 resolves components through the surface's catalog, with no fallback,
// so a surface published without catalogId is stored with the chat catalog.
func TestStoredSurfaceNamesItsCatalog(t *testing.T) {
	got, err := Validate([]byte(`[{"version":"1.0","createSurface":{"surfaceId":"s1"}},` +
		`{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":"x","catalogId":"` + CatalogID + `"}]}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got.Messages[0]), `"catalogId":"`+CatalogID+`"`) {
		t.Fatalf("createSurface without its catalog: %s", got.Messages[0])
	}
	if strings.Contains(string(got.Messages[1]), "catalogId") {
		t.Fatalf("component keeps its own catalog id: %s", got.Messages[1])
	}
}

// v1.0 spells the field @accessibility; the bare name is accepted and stored
// under the protocol name.
func TestAccessibilityUsesTheProtocolName(t *testing.T) {
	for _, key := range []string{"@accessibility", "accessibility"} {
		got, err := Validate(surface(t, `[{"id":"root","component":"Status","state":"idle","label":"x","`+key+`":{"label":"Session state"}}]`))
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		out := string(got.Messages[1])
		if !strings.Contains(out, `"@accessibility":{"label":"Session state"}`) || strings.Contains(out, `"accessibility"`) {
			t.Fatalf("%s stored as %s", key, out)
		}
	}
	_, err := Validate(surface(t, `[{"id":"root","component":"Text","text":"x","accessibility":{"label":"a"},"@accessibility":{"label":"b"}}]`))
	wantProblem(t, err, "@accessibility")
}

// hidden is a dynamic boolean: the renderer refuses a literal string.
func TestAccessibilityHiddenIsBoolean(t *testing.T) {
	for _, hidden := range []string{`true`, `false`, `{"@path":"/quiet"}`} {
		if _, err := Validate(surface(t, `[{"id":"root","component":"Text","text":"x","@accessibility":{"hidden":`+hidden+`}}]`)); err != nil {
			t.Fatalf("hidden %s refused: %v", hidden, err)
		}
	}
	for _, key := range []string{"@accessibility", "accessibility"} {
		_, err := Validate(surface(t, `[{"id":"root","component":"Text","text":"x","`+key+`":{"hidden":"false"}}]`))
		wantProblem(t, err, "hidden")
	}
}

func TestPassedStatus(t *testing.T) {
	got, err := Validate(surface(t, `[
		{"id":"root","component":"Row","children":["a"]},
		{"id":"a","component":"Status","state":"passed","label":"Checks passed"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Warnings) != 0 {
		t.Fatalf("warnings = %v", got.Warnings)
	}
	got, err = Validate(surface(t, `[{"id":"root","component":"Status","state":"ready","label":"CI passing"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "passed") {
		t.Fatalf("want a passed-vs-ready warning, got %v", got.Warnings)
	}
}

func TestActionBoundary(t *testing.T) {
	cases := map[string]struct{ components, want string }{
		"button":            {`[{"id":"root","component":"Button","label":"Go","action":{"event":{"name":"go"}}}]`, "read-only"},
		"choice":            {`[{"id":"root","component":"ChoiceList","options":[{"value":"a","label":"A"},{"value":"b","label":"B"}],"value":[]}]`, "read-only"},
		"action on text":    {`[{"id":"root","component":"Text","text":"x","action":{"event":{"name":"go"}}}]`, "read-only"},
		"function call":     {`[{"id":"root","component":"Text","text":{"@call":"openUrl","args":{"url":"https://x.test"}}}]`, "functions"},
		"image":             {`[{"id":"root","component":"Image","url":"https://x.test/a.png"}]`, "not in Orchestrator's chat catalog"},
		"html prop":         {`[{"id":"root","component":"Text","text":"x","html":"<b>x</b>"}]`, `"html"`},
		"url ref":           {`[{"id":"root","component":"EntityLink","kind":"pullRequest","ref":"https://github.com/a/b/pull/1"}]`, "ref"},
		"js ref":            {`[{"id":"root","component":"EntityLink","kind":"file","ref":"javascript:alert(1)"}]`, "ref"},
		"escaping file":     {`[{"id":"root","component":"EntityLink","kind":"artifact","ref":"../../etc/passwd"}]`, "ref"},
		"absolute file":     {`[{"id":"root","component":"EntityLink","kind":"file","ref":"/etc/passwd"}]`, "ref"},
		"url cell":          {`[{"id":"root","component":"Table","columns":[{"key":"p","label":"PR","kind":"entity"}],"rows":[{"p":{"kind":"pullRequest","ref":"http://evil.test"}}]}]`, "ref"},
		"template children": {`[{"id":"root","component":"Column","children":{"componentId":"t","path":"/items"}},{"id":"t","component":"Text","text":"x"}]`, "list children by id"},
		"metadata":          {`[{"id":"root","component":"Text","text":"x","metadata":{"extensions":{}}}]`, `"metadata"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Validate(surface(t, tc.components))
			wantProblem(t, err, tc.want)
		})
	}
}

func TestValidEntityRefs(t *testing.T) {
	_, err := Validate(surface(t, `[
		{"id":"root","component":"Column","divided":true,"children":["s","p","d","a","f","b"]},
		{"id":"s","component":"EntityLink","kind":"session","ref":"agent-orchestrator-48"},
		{"id":"p","component":"EntityLink","kind":"pullRequest","ref":"acme/app#331","label":"#331 fix cache"},
		{"id":"d","component":"EntityLink","kind":"decision","ref":"dec_979d59e9-bde9-435d-acef-15b3a6aa65a0"},
		{"id":"a","component":"EntityLink","kind":"artifact","ref":"reports/2026-12-01 summary.md"},
		{"id":"f","component":"EntityLink","kind":"file","ref":"backend/internal/a2ui/a2ui.go"},
		{"id":"b","component":"EntityLink","kind":"branch","ref":"feat/cache-lock"}]`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestStructure(t *testing.T) {
	cases := map[string]struct{ components, want string }{
		"duplicate child": {`[{"id":"root","component":"Column","children":["a","a"]},{"id":"a","component":"Text","text":"x"}]`, "more than once"},
		"no root":         {`[{"id":"a","component":"Text","text":"x"}]`, `no component has the id "root"`},
		"dangling":        {`[{"id":"root","component":"Column","children":["a"]}]`, `"a", which is not defined`},
		"two parents":     {`[{"id":"root","component":"Column","children":["a","b"]},{"id":"a","component":"Row","children":["c"]},{"id":"b","component":"Row","children":["c"]},{"id":"c","component":"Text","text":"x"}]`, "more than one parent"},
		"unreachable":     {`[{"id":"root","component":"Text","text":"x"},{"id":"lost","component":"Text","text":"y"}]`, "not reachable"},
		"cycle":           {`[{"id":"root","component":"Column","children":["a"]},{"id":"a","component":"Column","children":["root"]}]`, "root"},
		"unknown":         {`[{"id":"root","component":"Fancy"}]`, "Fancy"},
		"bad enum":        {`[{"id":"root","component":"Status","state":"great","label":"x"}]`, "state"},
		"missing":         {`[{"id":"root","component":"Status","state":"idle"}]`, `"label" is required`},
		"bad path":        {`[{"id":"root","component":"Text","text":{"@path":"name"}}]`, "JSON pointer"},
		"cell kind":       {`[{"id":"root","component":"Table","columns":[{"key":"s","label":"State","kind":"status"}],"rows":[{"s":42}]}]`, "status"},
		"row key":         {`[{"id":"root","component":"Table","columns":[{"key":"a","label":"A"}],"rows":[{"a":"1","b":"2"}]}]`, `"b"`},
		"control chars":   {`[{"id":"root","component":"Text","text":"a\u0007b"}]`, "control"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Validate(surface(t, tc.components))
			wantProblem(t, err, tc.want)
		})
	}
	t.Run("depth and reachability", func(t *testing.T) {
		nodes := []string{`{"id":"root","component":"Column","children":["n1"]}`}
		for i := 1; i <= maxTreeDepth; i++ {
			nodes = append(nodes, fmt.Sprintf(`{"id":"n%d","component":"Column","children":["n%d"]}`, i, i+1))
		}
		nodes = append(nodes, fmt.Sprintf(`{"id":"n%d","component":"Text","text":"x"}`, maxTreeDepth+1))
		_, err := Validate(surface(t, `[`+strings.Join(nodes, ",")+`]`))
		wantProblem(t, err, "nested deeper")
		if strings.Contains(err.Error(), "not reachable") {
			t.Fatal(err)
		}
	})
}

func TestMessages(t *testing.T) {
	text := `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":"x"}]}}`
	cases := map[string]struct{ raw, want string }{
		"not json":       {`[`, "not valid JSON"},
		"empty":          {`[]`, "no messages"},
		"no create":      {`[` + text + `]`, "createSurface"},
		"wrong version":  {`[{"version":"0.9","createSurface":{"surfaceId":"s1"}},` + text + `]`, "version"},
		"other catalog":  {`[{"version":"1.0","createSurface":{"surfaceId":"s1","catalogId":"https://a2ui.org/basic"}},` + text + `]`, "catalogId"},
		"two surfaces":   {`[{"version":"1.0","createSurface":{"surfaceId":"s1"}},{"version":"1.0","createSurface":{"surfaceId":"s2"}},` + text + `]`, "one surface"},
		"other surface":  {`[{"version":"1.0","createSurface":{"surfaceId":"s1"}},{"version":"1.0","updateComponents":{"surfaceId":"zz","components":[{"id":"root","component":"Text","text":"x"}]}}]`, `"zz"`},
		"delete":         {`[{"version":"1.0","createSurface":{"surfaceId":"s1"}},` + text + `,{"version":"1.0","deleteSurface":{"surfaceId":"s1"}}]`, "deleteSurface"},
		"send data back": {`[{"version":"1.0","createSurface":{"surfaceId":"s1","sendDataModel":true}},` + text + `]`, "sendDataModel"},
		"two kinds":      {`[{"version":"1.0","createSurface":{"surfaceId":"s1"},"deleteSurface":{"surfaceId":"s1"}}]`, "exactly one"},
		"no components":  {`[{"version":"1.0","createSurface":{"surfaceId":"s1"}}]`, "no components"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Validate([]byte(tc.raw))
			wantProblem(t, err, tc.want)
		})
	}
	t.Run("batches", func(t *testing.T) {
		create := `{"version":"1.0","createSurface":{"surfaceId":"s1"}}`
		inline := `{"version":"1.0","createSurface":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":"x"}]}}`
		root := `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":"x"}]}}`
		parent := `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Column","children":["a"]}]}}`
		child := `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"a","component":"Text","text":"x"}]}}`
		pair := `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Column","children":["a"]},{"id":"a","component":"Text","text":"x"}]}}`
		cases := map[string]struct{ raw, want string }{
			"missing components after inline": {`[` + inline + `,{"version":"1.0","updateComponents":{"surfaceId":"s1"}}]`, "components"},
			"duplicate ids":                   {`[` + create + `,{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":"x"},{"id":"root","component":"Text","text":"y"}]}}]`, "duplicate"},
			"late child":                      {`[` + create + `,` + parent + `,` + child + `]`, "not defined"},
			"inline late child":               {`[{"version":"1.0","createSurface":{"surfaceId":"s1","components":[{"id":"root","component":"Column","children":["a"]}]}},` + child + `]`, "not defined"},
			"empty create":                    {`[` + create + `,` + root + `]`, ""},
			"replace across batches":          {`[` + create + `,` + root + `,` + pair + `]`, ""},
			"replace parent with leaf":        {`[` + create + `,` + pair + `,` + root + `]`, "not reachable"},
			"add disconnected leaf":           {`[` + create + `,` + root + `,` + child + `]`, "not reachable"},
			"missing surface":                 {`[` + inline + `,{"version":"1.0","updateDataModel":{"value":{}}}]`, "surfaceId must"},
			"update before create":            {`[{"version":"1.0","updateDataModel":{"surfaceId":"s1","value":{}}},` + inline + `]`, "before createSurface"},
			"invalid sendDataModel":           {`[{"version":"1.0","createSurface":{"surfaceId":"s1","sendDataModel":"false"}},` + root + `]`, "sendDataModel"},
			"false sendDataModel":             {`[{"version":"1.0","createSurface":{"surfaceId":"s1","sendDataModel":false}},` + root + `]`, ""},
		}
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				_, err := Validate([]byte(tc.raw))
				if tc.want != "" {
					wantProblem(t, err, tc.want)
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

func TestSingleMessageObjectAndInlineComponents(t *testing.T) {
	got, err := Validate([]byte(`{"version":"1.0","createSurface":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":{"@path":"/greeting"}}],"dataModel":{"greeting":"Hello"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.SurfaceID != "s1" || len(got.Messages) != 1 || !slices.Equal(got.Components, []string{"Text"}) {
		t.Fatalf("got %+v", got)
	}
}

func TestDataModelUpdate(t *testing.T) {
	_, err := Validate(surface(t, `[{"id":"root","component":"Text","text":{"@path":"/a/b"}}]`,
		`{"version":"1.0","updateDataModel":{"surfaceId":"s1","path":"/a","value":{"b":"hi"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Validate(surface(t, `[{"id":"root","component":"Text","text":"x"}]`,
		`{"version":"1.0","updateDataModel":{"surfaceId":"s1","path":"/a"}}`))
	wantProblem(t, err, `"value" is required`)
	t.Run("pointers", func(t *testing.T) {
		for _, path := range []string{"", "/", "/a~1b/~0", "/a/~2", "/a/~", "/__proto__/x", "/a/constructor", "/prototype"} {
			valid := path == "/" || path == "/a~1b/~0"
			quoted := strconv.Quote(path)
			update := `{"version":"1.0","updateDataModel":{"surfaceId":"s1","path":` + quoted + `,"value":{}}}`
			_, err := Validate(surface(t, `[{"id":"root","component":"Text","text":"x"}]`, update))
			if (err == nil) != (valid || path == "") {
				t.Errorf("update path %q: %v", path, err)
			}
			for _, attrs := range []string{`"text":{"@path":` + quoted + `}`, `"text":"x","@accessibility":{"hidden":{"@path":` + quoted + `}}`} {
				_, err := Validate(surface(t, `[{"id":"root","component":"Text",`+attrs+`}]`))
				if (err == nil) != valid {
					t.Errorf("binding %s: %v", attrs, err)
				}
			}
		}
	})
}

func TestLimits(t *testing.T) {
	children := make([]string, 0, maxComponents)
	nodes := make([]component, 0, maxComponents)
	for i := 1; i < maxComponents; i++ {
		id := fmt.Sprintf("n-%d", i)
		children = append(children, id)
		nodes = append(nodes, component{"id": id, "component": "Text", "text": "x"})
	}
	nodes = append(nodes, component{"id": "root", "component": "Column", "children": children})
	batch, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Validate(surface(t, string(batch))); err != nil {
		t.Fatal(err)
	}
	_, err = Validate(surface(t, string(batch), `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"extra","component":"Text","text":"x"}]}}`))
	wantProblem(t, err, "limit is 300")
	big := `[{"id":"root","component":"Text","text":"` + strings.Repeat("a", MaxPayloadBytes) + `"}]`
	_, err = Validate(surface(t, big))
	wantProblem(t, err, "bytes")

	rows := make([]string, maxTableRows+1)
	for i := range rows {
		rows[i] = `{"a":"x"}`
	}
	_, err = Validate(surface(t, `[{"id":"root","component":"Table","columns":[{"key":"a","label":"A"}],"rows":[`+strings.Join(rows, ",")+`]}]`))
	wantProblem(t, err, "rows")
	for _, id := range []string{strings.Repeat("a", 65), strings.Repeat("-", 65), "a\u0001b"} {
		data, _ := json.Marshal([]any{map[string]any{"id": "root", "component": "Column", "children": []string{id}}, map[string]any{"id": id, "component": "Text", "text": "x"}})
		_, err := Validate(surface(t, string(data)))
		wantProblem(t, err, "component 2: id")
	}
	updates := make([]string, 400)
	for i := range updates {
		updates[i] = `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":"ok"}]}}`
	}
	if _, err := Validate(surface(t, `[{"id":"root","component":"Text","text":"first"}]`, updates...)); err != nil {
		t.Fatalf("repeated definitions across updates: %v", err)
	}
	_, err = Validate(surface(t, `[{"id":"root","component":"Column","children":["a-b"]},{"id":"a-b","component":"Text","text":"one"}]`, `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"a-b","component":"Text","text":"two"}]}}`))
	if err != nil {
		t.Fatalf("cross-update reuse: %v", err)
	}
}

func TestManyProblemsReportedTogether(t *testing.T) {
	_, err := Validate(surface(t, `[
		{"id":"root","component":"Column","children":["a","b"]},
		{"id":"a","component":"Status","state":"great","label":"x"},
		{"id":"b","component":"EntityLink","kind":"file","ref":"/abs"}]`))
	if n := len(problems(t, err)); n < 2 {
		t.Fatalf("want both problems, got %d", n)
	}
	if !strings.Contains(err.Error(), "\n- ") {
		t.Fatalf("error should list problems one per line: %q", err.Error())
	}
}

func TestLintWarnings(t *testing.T) {
	got, err := Validate(surface(t, `[
		{"id":"root","component":"Column","children":["h1","h2","row","list"]},
		{"id":"h1","component":"Text","variant":"heading","text":"One"},
		{"id":"h2","component":"Text","variant":"heading","text":"Two"},
		{"id":"row","component":"Row","children":["s1","s2"]},
		{"id":"s1","component":"Status","state":"idle","label":"a"},
		{"id":"s2","component":"Status","state":"idle","label":"b"},
		{"id":"list","component":"Column","divided":true,"children":["inner"]},
		{"id":"inner","component":"Column","divided":true,"children":["t"]},
		{"id":"t","component":"Text","text":"**bold** see https://x.test"}]`))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(got.Warnings, "\n")
	for _, want := range []string{"headings", "Status", "divided", "Markdown", "URL"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no warning mentions %q:\n%s", want, joined)
		}
	}
	t.Run("final definitions and stable warnings", func(t *testing.T) {
		raw := surface(t, `[{"id":"root","component":"Column","children":["a","b","c"]},{"id":"a","component":"Text","text":"**old**"},{"id":"b","component":"Table","columns":[{"key":"s","label":"State","kind":"status"}],"rows":[{"s":{"state":"ready","label":"Checks passed"}}]},{"id":"c","component":"Status","state":"ready","label":"CI passing"}]`, `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"a","component":"Text","text":"ordinary"},{"id":"b","component":"Table","columns":[{"key":"s","label":"State","kind":"status"}],"rows":[{"s":{"state":"ready","label":"Ready to merge"}}]}]}}`)
		first, err := Validate(raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(first.Warnings) != 1 || !strings.Contains(first.Warnings[0], "Status") {
			t.Fatalf("warnings = %v", first.Warnings)
		}
		raw = surface(t, `[{"id":"root","component":"Table","columns":[{"key":"z","label":"State","kind":"status"},{"key":"a","label":"Other","kind":"status"}],"rows":[{"z":{"state":"ready","label":"Checks passed"},"a":{"state":"ready","label":"CI passing"}}]}]`)
		table, err := Validate(raw)
		if err != nil || len(table.Warnings) != 2 || !strings.Contains(table.Warnings[0], "rows[0].a") {
			t.Fatalf("table warnings = %v, %v", table.Warnings, err)
		}
		encoded, _ := json.Marshal(table.Messages)
		for range 10 {
			again, err := Validate(encoded)
			if err != nil || !slices.Equal(table.Warnings, again.Warnings) {
				t.Fatalf("revalidated table warnings = %v, %v", again.Warnings, err)
			}
		}
	})
	t.Run("final occurrence order and aliases", func(t *testing.T) {
		raw := surface(t, `[{"id":"root","component":"Column","children":["a","b"]},{"id":"a","component":"Table","columns":[{"key":"s","label":"State","kind":"status"}],"rows":[{"s":{"state":"ready","label":"old passed"}}]},{"id":"b","component":"Table","columns":[{"key":"s","label":"State","kind":"status"}],"rows":[{"s":{"state":"ready","label":"B passed"}}]}]`, `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"a","component":"Table","accessibility":{"label":"**new**"},"columns":[{"key":"s","label":"State","kind":"status"}],"rows":[{"s":{"state":"ready","label":"A passed"}}]}]}}`)
		got, err := Validate(raw)
		if err != nil || len(got.Warnings) != 3 || !strings.Contains(got.Warnings[0], `"b"`) || !strings.Contains(got.Warnings[1], `"a"`) || !strings.Contains(got.Warnings[2], "accessibility.label") {
			t.Fatalf("warnings = %v, %v", got.Warnings, err)
		}
		_, err = Validate(surface(t, `[{"id":"root","component":"Text","text":3}]`, `{"version":"1.0","updateComponents":{"surfaceId":"s1","components":[{"id":"root","component":"Text","text":"valid"}]}}`))
		wantProblem(t, err, "must be a string")
	})
	t.Run("caps", func(t *testing.T) {
		for _, tc := range []struct {
			text string
			want bool
		}{{"已通过", false}, {"ÉÉÉ", false}, {"READY hello", false}, {"READY", true}, {"CI API", false}} {
			if got := allCaps(tc.text); got != tc.want {
				t.Errorf("allCaps(%q) = %v", tc.text, got)
			}
		}
	})
	t.Run("warning cap", func(t *testing.T) {
		rows := make([]any, 100)
		for i := range rows {
			rows[i] = map[string]any{"s": "**bold** https://x.test"}
		}
		data, _ := json.Marshal([]any{map[string]any{"id": "root", "component": "Table", "columns": []any{map[string]any{"key": "s", "label": "State"}}, "rows": rows}})
		got, err := Validate(surface(t, string(data)))
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Warnings) != maxProblems+1 || !strings.Contains(got.Warnings[maxProblems], "not listed") {
			t.Fatalf("got %d warnings", len(got.Warnings))
		}
	})
	t.Run("duplicate column retains first kind", func(t *testing.T) {
		_, err := Validate(surface(t, `[{"id":"root","component":"Table","columns":[{"key":"s","label":"State","kind":"status"},{"key":"s","label":"Other","kind":"text"}],"rows":[{"s":{"state":"passed","label":"Passed"}}]}]`))
		ps := problems(t, err)
		if len(ps) != 1 || !strings.Contains(ps[0], "used twice") {
			t.Fatalf("problems = %v", ps)
		}
	})
}

// The stored messages are standard A2UI v1.0 and the same bytes every time.
func TestOutputIsDeterministicV1(t *testing.T) {
	raw, err := os.ReadFile("testdata/replies/codex-p07-fleet.json")
	if err != nil {
		t.Fatal(err)
	}
	a, err := Validate(raw)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Validate(raw)
	ja, _ := json.Marshal(a.Messages)
	jb, _ := json.Marshal(b.Messages)
	if string(ja) != string(jb) {
		t.Fatal("output differs between runs")
	}
	again, err := Validate(ja)
	if err != nil {
		t.Fatalf("validator refuses its own output: %v", err)
	}
	jc, _ := json.Marshal(again.Messages)
	if string(jc) != string(ja) {
		t.Fatal("validating the output changed it")
	}
	for _, m := range a.Messages {
		var v map[string]any
		if err := json.Unmarshal(m, &v); err != nil || v["version"] != "1.0" {
			t.Fatalf("message is not v1.0: %s", m)
		}
	}
}
