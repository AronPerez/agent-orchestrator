// Package a2ui checks the A2UI surfaces agents publish into their chat thread
// before the daemon stores them. A2UI (a2ui.org, protocol v1.0) describes UI as
// JSON: a flat list of components from a catalog the app defines, plus a data
// model. Orchestrator's chat catalog is read-only in this pilot: text, layout,
// tables, statuses and typed links to Orchestrator objects. It has no buttons,
// inputs, functions, URLs or HTML, so a surface can show something but never
// act, and the host, not the agent, resolves every link.
//
// Validate is the host's boundary. It accepts standard v1.0 messages, refuses
// anything outside the catalog with every problem listed for the agent to fix
// in one pass, renames component ids the A2UI SDKs reject (such as
// "pr-status") instead of failing on them, and returns the messages the
// desktop app renders. The renderer checks them again against the same
// catalog.
package a2ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const (
	// ProtocolVersion is the A2UI protocol version every message carries.
	ProtocolVersion = "1.0"
	// CatalogID names Orchestrator's chat catalog. createSurface may name it
	// or leave it out; any other catalog is refused.
	CatalogID = "https://orchestrator.local/catalogs/ao-chat/v1/catalog.json"
	// MaxPayloadBytes caps one published surface.
	MaxPayloadBytes = 128 << 10

	maxComponents   = 300
	maxTableColumns = 10
	maxTableRows    = 200
	maxStringRunes  = 2000
	maxTreeDepth    = 16
	maxValueDepth   = 10
	maxIDRunes      = 64
	maxProblems     = 25
)

// Harness reports whether the pilot is offered to an agent: Claude Code and
// Codex, the two measured writing valid surfaces for this catalog.
func Harness(harness domain.AgentHarness) bool {
	return harness == domain.HarnessClaudeCode || harness == domain.HarnessCodex
}

// ErrInvalid reports a surface the agent must fix before it is published.
var ErrInvalid = errors.New("invalid A2UI surface")

// InvalidError lists every problem found, so one repair can fix them all.
type InvalidError struct {
	Problems []string
}

func (e *InvalidError) Error() string {
	return "the surface is not valid for Orchestrator's A2UI chat catalog:\n- " + strings.Join(e.Problems, "\n- ")
}

func (e *InvalidError) Unwrap() error { return ErrInvalid }

// Surface is a checked surface, ready to store and render.
type Surface struct {
	// SurfaceID is the createSurface id.
	SurfaceID string
	// Messages are the standard A2UI v1.0 messages to render, with ids renamed.
	Messages []json.RawMessage
	// Components lists the catalog components used, sorted.
	Components []string
	// Renamed maps each component id that was not an identifier to its new id.
	Renamed map[string]string
	// Warnings are design notes the agent should heed next time; they do not
	// stop the surface from being published.
	Warnings []string
}

// The catalog's components and the states and kinds they accept.
var (
	catalogComponents = []string{"Column", "EntityLink", "Row", "Status", "Table", "Text"}
	statusStates      = []string{"working", "needsYou", "validating", "inReview", "ready", "passed", "merged", "failed", "idle"}
	entityKinds       = []string{"session", "pullRequest", "artifact", "decision", "file", "branch"}
	columnKinds       = []string{"text", "code", "number", "status", "entity"}
	textVariants      = []string{"body", "secondary", "caption", "heading", "code"}
	gaps              = []string{"tight", "normal", "group"}
	aligns            = []string{"start", "center", "end", "baseline"}
	justifies         = []string{"start", "end", "spaceBetween"}
	liveModes         = []string{"off", "polite", "assertive"}

	// interactiveComponents act on the agent or the app. The read-only pilot
	// has none of them.
	interactiveComponents = []string{"Button", "ChoiceList", "ChoicePicker", "CheckBox", "TextField", "Slider", "DateTimeInput", "MultipleChoice"}
)

var (
	identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	surfaceID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

	// Typed references the host resolves. None may be a URL.
	sessionRef  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	prRef       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}#[1-9][0-9]{0,9}$`)
	decisionRef = regexp.MustCompile(`^dec_[A-Za-z0-9-]{1,64}$`)
	branchRef   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,254}$`)

	urlText      = regexp.MustCompile(`(?i)\b(?:https?|ftp|file|javascript|data|ao)://|\bwww\.[a-z0-9-]+\.`)
	markdownText = regexp.MustCompile("(?m)\\*\\*|\\[[^\\]]+\\]\\(|`|^#{1,6} |^\\s*[-*] ")
	emojiText    = regexp.MustCompile(`[\x{1F300}-\x{1FAFF}\x{2600}-\x{27BF}]`)
	passedLabel  = regexp.MustCompile(`(?i)\bpass(ed|ing|es)?\b|\bgreen\b|\bsucceed(ed)?\b`)
)

type component = map[string]any

type validator struct {
	problems        []string
	warnings        []string
	finalDefinition bool
	surface         string
	// texts are the literal strings a reader sees, for the design lint.
	texts []textAt
}

type textAt struct{ where, text string }

func (v *validator) fail(format string, args ...any) {
	if len(v.problems) < maxProblems {
		v.problems = append(v.problems, fmt.Sprintf(format, args...))
	} else if len(v.problems) == maxProblems {
		v.problems = append(v.problems, "more problems not listed; fix these first")
	}
}

func (v *validator) warn(format string, args ...any) {
	if len(v.warnings) < maxProblems {
		v.warnings = append(v.warnings, fmt.Sprintf(format, args...))
	} else if len(v.warnings) == maxProblems {
		v.warnings = append(v.warnings, "more warnings not listed; address these first")
	}
}

// Validate checks raw, a JSON array of A2UI v1.0 messages (or one message
// object) for one surface, and returns the surface to publish.
func Validate(raw []byte) (Surface, error) {
	if len(raw) > MaxPayloadBytes {
		return Surface{}, &InvalidError{Problems: []string{fmt.Sprintf("the surface is %d bytes; the limit is %d", len(raw), MaxPayloadBytes)}}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var doc any
	if err := decoder.Decode(&doc); err != nil {
		return Surface{}, &InvalidError{Problems: []string{"the messages are not valid JSON: " + err.Error()}}
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Surface{}, &InvalidError{Problems: []string{"the messages are not valid JSON: unexpected data after the first value"}}
	}
	var messages []any
	switch d := doc.(type) {
	case []any:
		messages = d
	case map[string]any:
		messages = []any{d}
	default:
		return Surface{}, &InvalidError{Problems: []string{"send a JSON array of A2UI messages"}}
	}
	if len(messages) == 0 {
		return Surface{}, &InvalidError{Problems: []string{"there are no messages; send createSurface, then updateComponents"}}
	}

	v := &validator{}
	var lists [][]any // every components list, in order
	created := false
	for i, m := range messages {
		kind, body := v.envelope(i, m)
		if body == nil {
			continue
		}
		where := fmt.Sprintf("message %d (%s)", i+1, kind)
		switch kind {
		case "createSurface":
			if created {
				v.fail("%s: publish one surface per call; this call already created %q", where, v.surface)
				continue
			}
			if i != 0 {
				v.fail("%s: createSurface must be the first message", where)
			}
			created = true
			v.createSurface(where, body)
		case "updateComponents":
			v.sameSurface(where, body, created)
			v.allowKeys(where, body, "surfaceId", "components")
			if _, ok := body["components"]; !ok {
				v.fail("%s: components must be a non-empty array", where)
			}
		case "updateDataModel":
			v.sameSurface(where, body, created)
			v.allowKeys(where, body, "surfaceId", "path", "value")
			v.dataModelUpdate(where, body)
		case "deleteSurface":
			v.fail("%s: deleteSurface is not available; a published surface stays in the thread, so publish a new one instead", where)
			continue
		}
		if list, ok := body["components"]; ok {
			items, ok := list.([]any)
			if !ok || len(items) == 0 {
				v.fail("%s: components must be a non-empty array", where)
				continue
			}
			lists = append(lists, items)
		}
	}
	if !created {
		v.fail("there is no createSurface message; start with one")
	}
	if len(lists) == 0 && created {
		v.fail("the surface has no components; send them in createSurface or updateComponents")
	}

	renamed, lastBatch := v.renameIDs(lists)
	if lastBatch == nil {
		return Surface{}, &InvalidError{Problems: v.problems}
	}
	comps := v.components(lists, lastBatch)
	if len(v.problems) > 0 {
		return Surface{}, &InvalidError{Problems: v.problems}
	}
	v.lint(comps)

	out := Surface{SurfaceID: v.surface, Renamed: renamed, Warnings: v.warnings}
	for _, m := range messages {
		encoded, err := json.Marshal(m)
		if err != nil {
			return Surface{}, fmt.Errorf("encode A2UI message: %w", err)
		}
		out.Messages = append(out.Messages, encoded)
	}
	for _, c := range comps {
		name, _ := c["component"].(string)
		out.Components = append(out.Components, name)
	}
	slices.Sort(out.Components)
	out.Components = slices.Compact(out.Components)
	if len(out.Renamed) == 0 {
		out.Renamed = nil
	}
	return out, nil
}

// envelope checks a message's version and finds its one body.
func (v *validator) envelope(i int, m any) (string, map[string]any) {
	where := fmt.Sprintf("message %d", i+1)
	msg, ok := m.(map[string]any)
	if !ok {
		v.fail("%s: each message must be a JSON object", where)
		return "", nil
	}
	if msg["version"] != ProtocolVersion {
		v.fail(`%s: "version" must be "1.0"`, where)
	}
	var kinds []string
	for key := range msg {
		switch key {
		case "version":
		case "createSurface", "updateComponents", "updateDataModel", "deleteSurface":
			kinds = append(kinds, key)
		default:
			v.fail("%s: unknown key %q", where, key)
		}
	}
	if len(kinds) != 1 {
		v.fail("%s: a message holds exactly one of createSurface, updateComponents, updateDataModel or deleteSurface", where)
		return "", nil
	}
	body, ok := msg[kinds[0]].(map[string]any)
	if !ok {
		v.fail("%s: %s must be an object", where, kinds[0])
		return "", nil
	}
	return kinds[0], body
}

func (v *validator) allowKeys(where string, obj map[string]any, keys ...string) {
	for key := range obj {
		if !slices.Contains(keys, key) {
			v.fail("%s: unknown property %q", where, key)
		}
	}
}

func (v *validator) createSurface(where string, body map[string]any) {
	for key, value := range body {
		switch key {
		case "surfaceId", "components":
		case "catalogId":
			if value != CatalogID {
				v.fail("%s: catalogId must be %q or left out", where, CatalogID)
			}
		case "dataModel":
			if _, ok := value.(map[string]any); !ok {
				v.fail("%s: dataModel must be an object", where)
			} else {
				v.value(where+" dataModel", value, 0)
			}
		case "sendDataModel":
			if value != false {
				v.fail("%s: sendDataModel is not available; this pilot is read-only and sends nothing back to the agent", where)
			}
		case "metadata":
			v.fail("%s: %q is not available", where, key)
		default:
			v.fail("%s: unknown property %q", where, key)
		}
	}
	// A component resolves through its surface's catalog; v1.0 has no fallback
	// when the agent leaves the catalog out, so the stored surface names it.
	body["catalogId"] = CatalogID
	v.surface = v.surfaceID(where, body)
}

func (v *validator) surfaceID(where string, body map[string]any) string {
	id, _ := body["surfaceId"].(string)
	if !surfaceID.MatchString(id) {
		v.fail("%s: surfaceId must be 1-128 ASCII characters, starting with a letter or digit and followed by letters, digits, '_', '.', ':' or '-'", where)
		return ""
	}
	return id
}

func (v *validator) sameSurface(where string, body map[string]any, created bool) {
	id := v.surfaceID(where, body)
	if !created {
		v.fail("%s: update before createSurface", where)
	} else if id != "" && v.surface != "" && id != v.surface {
		v.fail("%s: surfaceId %q does not match createSurface (%q)", where, id, v.surface)
	}
}

func (v *validator) dataModelUpdate(where string, body map[string]any) {
	if path, ok := body["path"]; ok {
		p, isString := path.(string)
		if !isString || (p != "" && !validPointer(p)) {
			v.fail("%s: path must be a valid JSON pointer starting with /, using ~0 or ~1 escapes and no forbidden segments", where)
		}
	}
	value, ok := body["value"]
	if !ok {
		v.fail(`%s: "value" is required (null deletes the key at path)`, where)
		return
	}
	v.value(where+" value", value, 0)
}

// value checks data-model JSON: bounded nesting and readable strings.
func (v *validator) value(where string, value any, depth int) {
	if depth > maxValueDepth {
		v.fail("%s: nested deeper than %d levels", where, maxValueDepth)
		return
	}
	switch val := value.(type) {
	case string:
		v.plain(where, val)
	case []any:
		for _, item := range val {
			v.value(where, item, depth+1)
		}
	case map[string]any:
		for key, item := range val {
			v.value(where+"/"+key, item, depth+1)
		}
	}
}

// plain checks a string a reader may see. Text is always drawn as plain text,
// never as Markdown or HTML.
func (v *validator) plain(where, s string) {
	if n := utf8.RuneCountInString(s); n > maxStringRunes {
		v.fail("%s: %d characters; the limit is %d", where, n, maxStringRunes)
	}
	for _, r := range s {
		if r == utf8.RuneError || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			v.fail("%s: contains a control character or invalid UTF-8", where)
			return
		}
	}
}

// renameIDs turns every component id that is not an identifier ("pr-status",
// "1st") into one ("pr_status", "_1st"), the rule the A2UI SDK validators
// apply, and rewrites the child lists that name it. A new id never takes one
// already in use.
func (v *validator) renameIDs(lists [][]any) (map[string]string, map[string]int) {
	taken := map[string]bool{}
	var odd []string
	lastBatch := map[string]int{}
	for batch, list := range lists {
		for i, item := range list {
			c, _ := item.(component)
			id, _ := c["id"].(string)
			if id == "" {
				continue
			}
			if utf8.RuneCountInString(id) > maxIDRunes {
				v.fail("component %d: id must be a string of 1-%d characters", i+1, maxIDRunes)
				return nil, nil
			}
			for _, r := range id {
				if r == utf8.RuneError || unicode.IsControl(r) {
					v.fail("component %d: id contains a control character or invalid UTF-8", i+1)
					return nil, nil
				}
			}
			previous, seen := lastBatch[id]
			if seen && previous == batch {
				v.fail("component %q: duplicate id in the same batch", id)
			}
			lastBatch[id] = batch
			if len(lastBatch) > maxComponents {
				v.fail("the surface has more than %d components; the limit is %d", maxComponents, maxComponents)
				return nil, nil
			}
			for _, child := range childIDs(c) {
				taken[child] = true
			}
			if identifier.MatchString(id) {
				taken[id] = true
			} else if !seen {
				odd = append(odd, id)
			}
		}
	}
	renamed := map[string]string{}
	nextSuffix := map[string]int{}
	for _, id := range odd {
		base := identifierFor(id)
		next := base
		n := max(2, nextSuffix[base])
		for taken[next] {
			suffix := "_" + strconv.Itoa(n)
			n++
			next = base[:min(len(base), maxIDRunes-len(suffix))] + suffix
		}
		nextSuffix[base] = n
		taken[next] = true
		renamed[id] = next
		lastBatch[next] = lastBatch[id]
		delete(lastBatch, id)
	}
	if len(renamed) == 0 {
		return renamed, lastBatch
	}
	for _, list := range lists {
		for _, item := range list {
			c, _ := item.(component)
			if c == nil {
				continue
			}
			if id, _ := c["id"].(string); renamed[id] != "" {
				c["id"] = renamed[id]
			}
			if children, ok := c["children"].([]any); ok {
				for i, child := range children {
					if s, _ := child.(string); renamed[s] != "" {
						children[i] = renamed[s]
					}
				}
			}
		}
	}
	return renamed, lastBatch
}

func identifierFor(id string) string {
	var b strings.Builder
	for _, r := range id {
		if r < utf8.RuneSelf && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		s = "_" + s
	}
	return s[:min(len(s), maxIDRunes)]
}

// components checks each component and returns the surface's components by
// id; a later definition of an id replaces an earlier one, as in A2UI.
func (v *validator) components(lists [][]any, lastBatch map[string]int) map[string]component {
	comps := map[string]component{}
	validTree := true
	for batch, list := range lists {
		for i, item := range list {
			c, ok := item.(component)
			if !ok {
				v.fail("component %d: must be a JSON object", i+1)
				continue
			}
			id, _ := c["id"].(string)
			if id == "" {
				v.fail("component %d: id must be a string of 1-%d characters", i+1, maxIDRunes)
				continue
			}
			v.finalDefinition = lastBatch[id] == batch
			v.component(id, c)
			comps[id] = c
		}
		if validTree {
			before := len(v.problems)
			v.tree(comps)
			validTree = len(v.problems) == before && before < maxProblems
		}
	}
	return comps
}

func (v *validator) component(id string, c component) {
	name, _ := c["component"].(string)
	where := fmt.Sprintf("component %q (%s)", id, name)
	if _, ok := c["action"]; ok {
		v.fail("%s: actions are not available; this pilot is read-only, so nothing on a surface can act. Ask in your reply text instead", where)
	}
	switch {
	case slices.Contains(interactiveComponents, name):
		v.fail("component %q is a %s: this pilot is read-only, so the chat catalog has no buttons or inputs. Ask the question in your reply text and let the person answer there", id, name)
		return
	case !slices.Contains(catalogComponents, name):
		v.fail("component %q: %q is not in Orchestrator's chat catalog; use one of %s", id, name, strings.Join(catalogComponents, ", "))
		return
	}
	props := map[string]func(string, any){}
	required := []string{}
	switch name {
	case "Text":
		props["text"] = v.dynamicString
		props["variant"] = v.enum(textVariants)
		required = append(required, "text")
	case "Column":
		props["children"] = v.children
		props["gap"] = v.enum(gaps)
		props["divided"] = v.boolean
		required = append(required, "children")
	case "Row":
		props["children"] = v.children
		props["gap"] = v.enum(gaps)
		props["align"] = v.enum(aligns)
		props["justify"] = v.enum(justifies)
		props["wrap"] = v.boolean
		required = append(required, "children")
	case "Table":
		props["caption"] = v.text
		props["columns"] = func(string, any) {} // checked with rows below
		props["rows"] = func(string, any) {}
		required = append(required, "columns", "rows")
	case "Status":
		props["state"] = v.enum(statusStates)
		props["label"] = v.dynamicString
		required = append(required, "state", "label")
	case "EntityLink":
		props["kind"] = v.enum(entityKinds)
		props["ref"] = func(string, any) {} // checked with kind below
		props["label"] = v.text
		required = append(required, "kind", "ref")
	}
	for key, value := range c {
		at := where + " " + key
		switch key {
		case "id", "component", "action":
		case "weight":
			if _, ok := value.(json.Number); !ok {
				v.fail("%s: must be a number", at)
			}
		case "@accessibility", "accessibility":
			v.accessibility(at, value)
		case "@catalogId", "catalogId":
			if value != CatalogID {
				v.fail("%s: must be %q or left out", at, CatalogID)
			}
		case "@metadata", "metadata":
			v.fail("%s: %q is not available", where, key)
		default:
			check, ok := props[key]
			if !ok {
				v.fail("%s: unknown property %q", where, key)
				continue
			}
			check(at, value)
		}
	}
	for _, key := range required {
		if _, ok := c[key]; !ok {
			v.fail("%s: %q is required", where, key)
		}
	}
	v.normaliseEnvelope(where, c)
	switch name {
	case "Table":
		v.table(where, c)
	case "EntityLink":
		kind, _ := c["kind"].(string)
		if ref, ok := c["ref"]; ok {
			v.entityRef(where+" ref", kind, ref)
		}
	}
}

// normaliseEnvelope writes a component's protocol fields under their v1.0
// names. The SDKs still read the bare names during the transition, but v1.0
// spells them @accessibility and @catalogId. A component's catalog is always
// the surface's, so its own catalog id is dropped.
func (v *validator) normaliseEnvelope(where string, c component) {
	if bare, ok := c["accessibility"]; ok {
		if _, both := c["@accessibility"]; both {
			v.fail("%s: give accessibility once, as @accessibility", where)
		}
		c["@accessibility"] = bare
		delete(c, "accessibility")
	}
	delete(c, "catalogId")
	delete(c, "@catalogId")
}

func (v *validator) enum(allowed []string) func(string, any) {
	return func(where string, value any) {
		if s, ok := value.(string); !ok || !slices.Contains(allowed, s) {
			v.fail("%s: must be one of %s", where, strings.Join(allowed, ", "))
		}
	}
}

func (v *validator) boolean(where string, value any) {
	if _, ok := value.(bool); !ok {
		v.fail("%s: must be true or false", where)
	}
}

func (v *validator) text(where string, value any) {
	s, ok := value.(string)
	if !ok {
		v.fail("%s: must be a string", where)
		return
	}
	v.plain(where, s)
	if v.finalDefinition {
		v.texts = append(v.texts, textAt{where, s})
	}
}

// dynamicString is a literal string or a binding to the data model. Function
// calls are not available.
func (v *validator) dynamicString(where string, value any) {
	switch val := value.(type) {
	case string:
		v.text(where, val)
	case map[string]any:
		if _, ok := val["@call"]; ok {
			v.fail("%s: functions are not available in Orchestrator's chat catalog; write the value as text", where)
			return
		}
		path, ok := val["@path"].(string)
		if !ok || len(val) != 1 {
			v.fail(`%s: must be a string or {"@path": "/a/b"}`, where)
			return
		}
		if !validPointer(path) {
			v.fail("%s: @path must be a valid JSON pointer starting with /, using ~0 or ~1 escapes and no forbidden segments", where)
		}
	default:
		v.fail("%s: must be a string", where)
	}
}

func isBinding(value any) bool {
	obj, ok := value.(map[string]any)
	if !ok || len(obj) != 1 {
		return false
	}
	path, ok := obj["@path"].(string)
	return ok && validPointer(path)
}

func validPointer(path string) bool {
	if !strings.HasPrefix(path, "/") {
		return false
	}
	for segment := range strings.SplitSeq(path[1:], "/") {
		for i := 0; i < len(segment); i++ {
			if segment[i] == '~' {
				if i+1 == len(segment) || (segment[i+1] != '0' && segment[i+1] != '1') {
					return false
				}
				i++
			}
		}
		if segment == "__proto__" || segment == "constructor" || segment == "prototype" {
			return false
		}
	}
	return true
}

func (v *validator) children(where string, value any) {
	list, ok := value.([]any)
	if !ok {
		v.fail("%s: list children by id, as an array of component ids; data-bound child templates are not supported", where)
		return
	}
	for _, child := range list {
		if s, ok := child.(string); !ok || s == "" {
			v.fail("%s: each child must be a component id", where)
		}
	}
}

func (v *validator) accessibility(where string, value any) {
	obj, ok := value.(map[string]any)
	if !ok {
		v.fail("%s: must be an object", where)
		return
	}
	for key, item := range obj {
		switch key {
		case "label", "description":
			v.dynamicString(where+"."+key, item)
		case "live":
			v.enum(liveModes)(where+"."+key, item)
		case "hidden":
			// A dynamic boolean: true, false or a data binding, never a string.
			if _, isBool := item.(bool); !isBool && !isBinding(item) {
				v.fail(`%s.hidden: must be true, false or {"@path": "/a/b"}`, where)
			}
		default:
			v.fail("%s: unknown property %q", where, key)
		}
	}
}

func (v *validator) table(where string, c component) {
	cols, ok := c["columns"].([]any)
	if !ok || len(cols) == 0 || len(cols) > maxTableColumns {
		if _, present := c["columns"]; present {
			v.fail("%s: columns must be an array of 1-%d columns", where, maxTableColumns)
		}
		return
	}
	kinds := map[string]string{}
	for i, col := range cols {
		at := fmt.Sprintf("%s columns[%d]", where, i)
		obj, ok := col.(map[string]any)
		if !ok {
			v.fail("%s: must be an object", at)
			continue
		}
		v.allowKeys(at, obj, "key", "label", "kind")
		key, _ := obj["key"].(string)
		if key == "" {
			v.fail(`%s: "key" is required`, at)
			continue
		}
		_, dup := kinds[key]
		if dup {
			v.fail("%s: key %q is used twice", at, key)
		}
		if _, ok := obj["label"]; !ok {
			v.fail(`%s: "label" is required`, at)
		} else {
			v.text(at+" label", obj["label"])
		}
		kind := "text"
		if k, ok := obj["kind"]; ok {
			v.enum(columnKinds)(at+" kind", k)
			kind, _ = k.(string)
		}
		if !dup {
			kinds[key] = kind
		}
	}
	rows, ok := c["rows"].([]any)
	if !ok {
		if _, present := c["rows"]; present {
			v.fail("%s: rows must be an array", where)
		}
		return
	}
	if len(rows) > maxTableRows {
		v.fail("%s: has %d rows; the limit is %d", where, len(rows), maxTableRows)
		return
	}
	for i, row := range rows {
		at := fmt.Sprintf("%s rows[%d]", where, i)
		obj, ok := row.(map[string]any)
		if !ok {
			v.fail("%s: must be an object keyed by column key", at)
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(obj)) {
			cell := obj[key]
			kind, known := kinds[key]
			if !known {
				v.fail("%s: has %q, which no column has", at, key)
				continue
			}
			v.cell(at+"."+key, kind, cell)
		}
	}
}

func (v *validator) cell(where, kind string, cell any) {
	if cell == nil {
		return
	}
	// Any column may hold plain text, such as "" or "None" for an empty cell.
	if s, ok := cell.(string); ok {
		v.text(where, s)
		return
	}
	switch kind {
	case "status":
		obj, ok := cell.(map[string]any)
		if !ok {
			v.fail(`%s: a status column needs {"state": ..., "label": ...}`, where)
			return
		}
		v.allowKeys(where, obj, "state", "label")
		v.enum(statusStates)(where+" state", obj["state"])
		if _, ok := obj["label"]; !ok {
			v.fail(`%s: "label" is required`, where)
			return
		}
		v.text(where+" label", obj["label"])
		if v.finalDefinition && obj["state"] == "ready" {
			v.readyLabel(where, obj["label"])
		}
	case "entity":
		obj, ok := cell.(map[string]any)
		if !ok {
			v.fail(`%s: an entity column needs {"kind": ..., "ref": ...}`, where)
			return
		}
		v.allowKeys(where, obj, "kind", "ref", "label")
		v.enum(entityKinds)(where+" kind", obj["kind"])
		kind, _ := obj["kind"].(string)
		v.entityRef(where+" ref", kind, obj["ref"])
		if label, ok := obj["label"]; ok {
			v.text(where+" label", label)
		}
	default:
		if _, ok := cell.(json.Number); !ok {
			v.fail("%s: a %s column holds text or a number", where, kind)
		}
	}
}

// entityRef checks a typed reference to an Orchestrator object. The host
// resolves it; it is never a URL or a path outside the workspace.
func (v *validator) entityRef(where, kind string, value any) {
	ref, ok := value.(string)
	if !ok || ref == "" {
		v.fail("%s: must be a non-empty string", where)
		return
	}
	v.plain(where, ref)
	var valid bool
	switch kind {
	case "session":
		valid = sessionRef.MatchString(ref)
	case "pullRequest":
		valid = prRef.MatchString(ref)
	case "decision":
		valid = decisionRef.MatchString(ref)
	case "branch":
		valid = branchRef.MatchString(ref) && !strings.Contains(ref, "..")
	case "artifact", "file":
		valid = relativePath(ref)
	default:
		return // the kind's own check reports it
	}
	if !valid {
		v.fail("%s: %q is not a %s reference; %s", where, ref, kind, refHint[kind])
	}
}

var refHint = map[string]string{
	"session":     "give the session id, e.g. agent-orchestrator-48",
	"pullRequest": "write owner/repo#123, never a URL",
	"decision":    "give the decision id, e.g. dec_1a2b",
	"branch":      "give the branch name, e.g. feat/cache-lock",
	"artifact":    "give the file's path in the session's artifact directory, never a URL or absolute path",
	"file":        "give a workspace-relative path, never a URL or absolute path",
}

func relativePath(ref string) bool {
	if len(ref) > 512 || strings.HasPrefix(ref, "/") || strings.ContainsAny(ref, `\:`) {
		return false
	}
	return !slices.Contains(strings.Split(ref, "/"), "..")
}

func (v *validator) readyLabel(where string, label any) {
	if s, ok := label.(string); ok && passedLabel.MatchString(s) {
		v.warn(`%s: "ready" means ready to merge; use the "passed" state for checks that passed`, where)
	}
}

// tree checks that the components form one tree from root.
func (v *validator) tree(comps map[string]component) {
	if len(comps) == 0 {
		return
	}
	if _, ok := comps["root"]; !ok {
		v.fail(`no component has the id "root"; the tree starts there`)
		return
	}
	parent := map[string]string{}
	ids := sortedIDs(comps)
	for _, id := range ids {
		for _, child := range childIDs(comps[id]) {
			switch {
			case child == "root":
				v.fail(`component %q lists "root" as a child; root is the top of the tree`, id)
			case comps[child] == nil:
				v.fail("component %q lists child %q, which is not defined", id, child)
			case parent[child] == id:
				v.fail("component %q lists child %q more than once", id, child)
			case parent[child] != "":
				v.fail("component %q has more than one parent (%q and %q); each component appears once", child, parent[child], id)
			default:
				parent[child] = id
			}
		}
	}
	seen := map[string]bool{}
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		if seen[id] || comps[id] == nil {
			return
		}
		seen[id] = true
		if depth == maxTreeDepth+1 {
			v.fail("component %q is nested deeper than %d levels", id, maxTreeDepth)
		}
		for _, child := range childIDs(comps[id]) {
			if child != "root" {
				walk(child, depth+1)
			}
		}
	}
	walk("root", 1)
	var lost []string
	for _, id := range ids {
		if !seen[id] {
			lost = append(lost, strconv.Quote(id))
		}
	}
	if len(lost) > 0 {
		v.fail("components not reachable from root: %s", strings.Join(lost, ", "))
	}
}

func childIDs(c component) []string {
	list, _ := c["children"].([]any)
	ids := make([]string, 0, len(list))
	for _, child := range list {
		if s, ok := child.(string); ok {
			ids = append(ids, s)
		}
	}
	return ids
}

func sortedIDs(comps map[string]component) []string {
	return slices.Sorted(maps.Keys(comps))
}

// lint adds design warnings: what DESIGN.md asks of compact operational UI.
// They never block publishing.
func (v *validator) lint(comps map[string]component) {
	slices.SortFunc(v.texts, func(a, b textAt) int {
		if n := strings.Compare(a.where, b.where); n != 0 {
			return n
		}
		return strings.Compare(a.text, b.text)
	})
	headings := 0
	for _, id := range sortedIDs(comps) {
		c := comps[id]
		switch c["component"] {
		case "Text":
			if c["variant"] == "heading" {
				headings++
			}
		case "Status":
			if c["state"] == "ready" {
				v.readyLabel(fmt.Sprintf("component %q (Status)", id), c["label"])
			}
		case "Row":
			n := 0
			for _, child := range childIDs(c) {
				if comps[child]["component"] == "Status" {
					n++
				}
			}
			if n > 1 {
				v.warn("Row %q has %d Status glyphs; show one status per item", id, n)
			}
		case "Column":
			if c["divided"] == true {
				for _, child := range childIDs(c) {
					if inner := comps[child]; inner["component"] == "Column" && inner["divided"] == true {
						v.warn("divided Column %q is nested in divided Column %q; use one shared list", child, id)
					}
				}
			}
		}
	}
	if headings > 1 {
		v.warn("%d headings; use at most one per surface", headings)
	}
	for _, t := range v.texts {
		if urlText.MatchString(t.text) {
			v.warn("%s: a URL is shown as plain text, not a link; name Orchestrator objects with EntityLink", t.where)
		}
		if markdownText.MatchString(t.text) {
			v.warn("%s: Markdown is shown as plain text; write plain sentences", t.where)
		}
		if emojiText.MatchString(t.text) {
			v.warn("%s: no emoji", t.where)
		}
		if allCaps(t.text) {
			v.warn("%s: use sentence case, not ALL CAPS", t.where)
		}
	}
}

var capsAllowed = []string{"PR", "PRS", "CI", "ID", "API", "UI", "URL", "JSON", "CLI", "SHA", "OK", "MCP", "ACP", "A2UI", "AO", "QA", "E2E", "SSE", "MD", "HTTP", "CSS", "HTML", "SQL"}

func allCaps(s string) bool {
	words := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	letters := 0
	for _, w := range words {
		upper := 0
		for _, r := range w {
			if unicode.IsLower(r) {
				return false
			}
			if unicode.IsUpper(r) {
				upper++
			}
		}
		if upper <= 2 || slices.Contains(capsAllowed, w) {
			continue
		}
		letters += upper
	}
	return letters > 4
}
