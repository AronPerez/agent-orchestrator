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

func (v *validator) readyLabel(where string, label any) {
	if s, ok := label.(string); ok && passedLabel.MatchString(s) {
		v.warn(`%s: "ready" means ready to merge; use the "passed" state for checks that passed`, where)
	}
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
