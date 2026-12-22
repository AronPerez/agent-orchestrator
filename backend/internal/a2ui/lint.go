package a2ui

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	urlText      = regexp.MustCompile(`(?i)\b(?:https?|ftp|file|javascript|data|ao)://|\bwww\.[a-z0-9-]+\.`)
	markdownText = regexp.MustCompile("(?m)\\*\\*|\\[[^\\]]+\\]\\(|`|^#{1,6} |^\\s*[-*] ")
	emojiText    = regexp.MustCompile(`[\x{1F300}-\x{1FAFF}\x{2600}-\x{27BF}]`)
	passedLabel  = regexp.MustCompile(`(?i)\bpass(ed|ing|es)?\b|\bgreen\b|\bsucceed(ed)?\b`)
)

type textAt struct{ where, text string }

type lintInput struct {
	texts      []textAt
	readyCells []textAt
}

func lint(comps map[string]component, final []component) []string {
	var in lintInput
	add := func(where string, value any) {
		if s, ok := value.(string); ok {
			in.texts = append(in.texts, textAt{where, s})
		}
	}
	for _, c := range final {
		id, _ := c["id"].(string)
		name, _ := c["component"].(string)
		where := fmt.Sprintf("component %q (%s)", id, name)
		for _, key := range []string{"accessibility", "@accessibility"} {
			if a, ok := c[key].(map[string]any); ok {
				for _, field := range []string{"label", "description"} {
					add(where+" "+key+"."+field, a[field])
				}
			}
		}
		switch name {
		case "Text":
			add(where+" text", c["text"])
		case "Status", "EntityLink":
			add(where+" label", c["label"])
		case "Table":
			add(where+" caption", c["caption"])
			cols, _ := c["columns"].([]any)
			for i, col := range cols {
				obj, _ := col.(map[string]any)
				add(fmt.Sprintf("%s columns[%d] label", where, i), obj["label"])
			}
			rows, _ := c["rows"].([]any)
			for i, row := range rows {
				obj, _ := row.(map[string]any)
				for _, key := range slices.Sorted(maps.Keys(obj)) {
					at := fmt.Sprintf("%s rows[%d].%s", where, i, key)
					cell := obj[key]
					add(at, cell)
					if value, ok := cell.(map[string]any); ok {
						add(at+" label", value["label"])
						if label, ok := value["label"].(string); ok && value["state"] == "ready" {
							in.readyCells = append(in.readyCells, textAt{at, label})
						}
					}
				}
			}
		}
	}
	return in.lint(comps)
}

func (in lintInput) lint(comps map[string]component) []string {
	var warnings []string
	warn := func(format string, args ...any) {
		warnings = appendDiagnostic(warnings, "more warnings not listed; address these first", format, args...)
	}
	readyLabel := func(where string, label any) {
		if s, ok := label.(string); ok && passedLabel.MatchString(s) {
			warn(`%s: "ready" means ready to merge; use the "passed" state for checks that passed`, where)
		}
	}
	for _, cell := range in.readyCells {
		readyLabel(cell.where, cell.text)
		if len(warnings) > maxProblems {
			return warnings
		}
	}
	slices.SortFunc(in.texts, func(a, b textAt) int {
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
				readyLabel(fmt.Sprintf("component %q (Status)", id), c["label"])
			}
		case "Row":
			n := 0
			for _, child := range childIDs(c) {
				if comps[child]["component"] == "Status" {
					n++
				}
			}
			if n > 1 {
				warn("Row %q has %d Status glyphs; show one status per item", id, n)
			}
		case "Column":
			if c["divided"] == true {
				for _, child := range childIDs(c) {
					if inner := comps[child]; inner["component"] == "Column" && inner["divided"] == true {
						warn("divided Column %q is nested in divided Column %q; use one shared list", child, id)
					}
				}
			}
		}
	}
	if headings > 1 {
		warn("%d headings; use at most one per surface", headings)
	}
	for _, t := range in.texts {
		if len(warnings) > maxProblems {
			break
		}
		if urlText.MatchString(t.text) {
			warn("%s: a URL is shown as plain text, not a link; name Orchestrator objects with EntityLink", t.where)
		}
		if markdownText.MatchString(t.text) {
			warn("%s: Markdown is shown as plain text; write plain sentences", t.where)
		}
		if emojiText.MatchString(t.text) {
			warn("%s: no emoji", t.where)
		}
		if allCaps(t.text) {
			warn("%s: use sentence case, not ALL CAPS", t.where)
		}
	}
	return warnings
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
