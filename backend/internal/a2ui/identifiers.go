package a2ui

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// normalizeIDs turns every component id that is not an identifier ("pr-status",
// "1st") into one ("pr_status", "_1st"), the rule the A2UI SDK validators
// apply, and rewrites the child lists that name it. A new id never takes one
// already in use.
func (v *validator) normalizeIDs(lists [][]any) (map[string]string, map[string]int) {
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
	if len(odd) == 0 {
		return nil, lastBatch
	}
	renamed := make(map[string]string, len(odd))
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
