package a2ui

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// validateBatches checks each component and returns the surface's components by
// id; a later definition of an id replaces an earlier one, as in A2UI.
func (v *validator) validateBatches(lists [][]any) map[string]component {
	comps := make(map[string]component)
	check := componentValidator{validator: v}
	validTree := true
	for _, list := range lists {
		treeChanged := false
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
			check.component(id, c)
			if prev := comps[id]; prev == nil || prev["children"] != nil || c["children"] != nil {
				treeChanged = true
			}
			comps[id] = c
		}
		if validTree && treeChanged {
			before := len(v.problems)
			v.tree(comps)
			validTree = len(v.problems) == before && before < maxProblems
		}
	}
	return comps
}

func resolvedComponents(comps map[string]component, lists [][]any) []component {
	var final []component
	seen := map[string]bool{}
	for i := len(lists) - 1; i >= 0; i-- {
		for j := len(lists[i]) - 1; j >= 0; j-- {
			c, _ := lists[i][j].(component)
			id, _ := c["id"].(string)
			if !seen[id] && comps[id] != nil {
				seen[id] = true
				final = append(final, c)
			}
		}
	}
	slices.Reverse(final)
	return final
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
	parent := make(map[string]string, len(comps))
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
	seen := make(map[string]bool, len(comps))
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
