package a2ui

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The catalog's components and the states and kinds they accept.
var (
	catalogComponents = slices.Sorted(maps.Keys(componentSpecs))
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

type componentProperty struct {
	name     string
	check    func(*validator, string, any)
	allowed  []string
	required bool
}

var componentSpecs = map[string][]componentProperty{
	"Text": {
		{name: "text", check: (*validator).dynamicString, required: true},
		{name: "variant", allowed: textVariants},
	},
	"Column": {
		{name: "children", check: (*validator).children, required: true},
		{name: "gap", allowed: gaps},
		{name: "divided", check: (*validator).boolean},
	},
	"Row": {
		{name: "children", check: (*validator).children, required: true},
		{name: "gap", allowed: gaps},
		{name: "align", allowed: aligns},
		{name: "justify", allowed: justifies},
		{name: "wrap", check: (*validator).boolean},
	},
	"Table": {
		{name: "caption", check: (*validator).text},
		{name: "columns", required: true},
		{name: "rows", required: true},
	},
	"Status": {
		{name: "state", allowed: statusStates, required: true},
		{name: "label", check: (*validator).dynamicString, required: true},
	},
	"EntityLink": {
		{name: "kind", allowed: entityKinds, required: true},
		{name: "ref", required: true},
		{name: "label", check: (*validator).text},
	},
}

var (
	// Typed references the host resolves. None may be a URL.
	sessionRef  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	prRef       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}#[1-9][0-9]{0,9}$`)
	decisionRef = regexp.MustCompile(`^dec_[A-Za-z0-9-]{1,64}$`)
	branchRef   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,254}$`)
)

func (v *validator) component(id string, c component) {
	name, _ := c["component"].(string)
	where := fmt.Sprintf("component %q (%s)", id, name)
	if _, ok := c["action"]; ok {
		v.fail("%s: actions are not available; this pilot is read-only, so nothing on a surface can act. Ask in your reply text instead", where)
	}
	props, known := componentSpecs[name]
	switch {
	case slices.Contains(interactiveComponents, name):
		v.fail("component %q is a %s: this pilot is read-only, so the chat catalog has no buttons or inputs. Ask the question in your reply text and let the person answer there", id, name)
		return
	case !known:
		v.fail("component %q: %q is not in Orchestrator's chat catalog; use one of %s", id, name, strings.Join(catalogComponents, ", "))
		return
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
			known := false
			for _, prop := range props {
				if prop.name != key {
					continue
				}
				known = true
				if prop.check != nil {
					prop.check(v, at, value)
				} else if prop.allowed != nil {
					v.enum(at, value, prop.allowed)
				}
				break
			}
			if !known {
				v.fail("%s: unknown property %q", where, key)
			}
		}
	}
	for _, prop := range props {
		if _, ok := c[prop.name]; prop.required && !ok {
			v.fail("%s: %q is required", where, prop.name)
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

func (v *validator) enum(where string, value any, allowed []string) {
	if s, ok := value.(string); !ok || !slices.Contains(allowed, s) {
		v.fail("%s: must be one of %s", where, strings.Join(allowed, ", "))
	}
}

func (v *validator) boolean(where string, value any) {
	if _, ok := value.(bool); !ok {
		v.fail("%s: must be true or false", where)
	}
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
			v.enum(where+"."+key, item, liveModes)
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
