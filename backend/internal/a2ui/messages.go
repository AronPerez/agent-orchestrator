package a2ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

func decodeMessages(raw []byte) ([]any, error) {
	if len(raw) > MaxPayloadBytes {
		return nil, &InvalidError{Problems: []string{fmt.Sprintf("the surface is %d bytes; the limit is %d", len(raw), MaxPayloadBytes)}}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var doc any
	if err := decoder.Decode(&doc); err != nil {
		return nil, &InvalidError{Problems: []string{"the messages are not valid JSON: " + err.Error()}}
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, &InvalidError{Problems: []string{"the messages are not valid JSON: unexpected data after the first value"}}
	}
	var messages []any
	switch d := doc.(type) {
	case []any:
		messages = d
	case map[string]any:
		messages = []any{d}
	default:
		return nil, &InvalidError{Problems: []string{"send a JSON array of A2UI messages"}}
	}
	if len(messages) == 0 {
		return nil, &InvalidError{Problems: []string{"there are no messages; send createSurface, then updateComponents"}}
	}

	return messages, nil
}

func (v *validator) validateMessages(messages []any) [][]any {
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

	return lists
}

var surfaceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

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
