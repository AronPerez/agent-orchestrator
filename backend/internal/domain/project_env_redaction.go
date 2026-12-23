package domain

import (
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// RedactedEnvValue is the fixed placeholder for saved environment values.
const RedactedEnvValue = "[REDACTED]"

// ErrInvalidEnvRename identifies an invalid environment rename.
var ErrInvalidEnvRename = errors.New("invalid environment rename")

// RestoreMaskedEnv preserves saved values for unchanged placeholders.
func RestoreMaskedEnv(env, current map[string]string, replace []string, rename map[string]string) (map[string]string, bool, error) {
	if env == nil {
		if len(rename) != 0 {
			return nil, false, ErrInvalidEnvRename
		}
		return nil, false, nil
	}
	sources := make(map[string]bool, len(rename))
	for name, source := range rename {
		_, sourceExists := current[source]
		_, sourceRetained := env[source]
		if !sourceExists || sourceRetained || sources[source] || name == source || env[name] != RedactedEnvValue || slices.Contains(replace, name) {
			return nil, false, ErrInvalidEnvRename
		}
		sources[source] = true
	}
	out := make(map[string]string, len(env))
	preserved := false
	for name, value := range env {
		source := name
		if oldName, ok := rename[name]; ok {
			source = oldName
		}
		if value == RedactedEnvValue && !slices.Contains(replace, name) {
			saved, ok := current[source]
			if !ok {
				return nil, false, ErrProjectConfigChanged
			}
			value = saved
			preserved = true
		}
		out[name] = value
	}
	return out, preserved, nil
}
