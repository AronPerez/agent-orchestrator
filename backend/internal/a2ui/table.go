package a2ui

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

func (v *componentValidator) table(where string, c component) {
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
			v.enum(at+" kind", k, columnKinds)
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

func (v *componentValidator) cell(where, kind string, cell any) {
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
		v.enum(where+" state", obj["state"], statusStates)
		if _, ok := obj["label"]; !ok {
			v.fail(`%s: "label" is required`, where)
			return
		}
		v.text(where+" label", obj["label"])
		if label, ok := obj["label"].(string); ok && v.input != nil && obj["state"] == "ready" {
			v.input.readyCells = append(v.input.readyCells, textAt{where, label})
		}
	case "entity":
		obj, ok := cell.(map[string]any)
		if !ok {
			v.fail(`%s: an entity column needs {"kind": ..., "ref": ...}`, where)
			return
		}
		v.allowKeys(where, obj, "kind", "ref", "label")
		v.enum(where+" kind", obj["kind"], entityKinds)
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
