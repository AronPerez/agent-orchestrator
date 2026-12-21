package a2ui

import (
	"fmt"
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
