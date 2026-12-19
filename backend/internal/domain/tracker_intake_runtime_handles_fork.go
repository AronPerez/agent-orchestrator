package domain

import "strings"

// NormalizeTrackerIntakeRuntimeHandles trims and deduplicates handles in first-seen order.
func NormalizeTrackerIntakeRuntimeHandles(handles []string) []string {
	seen := make(map[string]struct{}, len(handles))
	unique := make([]string, 0, len(handles))
	for _, handle := range handles {
		handle = strings.TrimSpace(handle)
		if handle == "" {
			continue
		}
		if _, exists := seen[handle]; exists {
			continue
		}
		seen[handle] = struct{}{}
		unique = append(unique, handle)
	}
	return unique
}
