package access

import (
	"encoding/json"
	"io/fs"
	"os"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// IssuedHere reports whether the token file at path holds the hash of secret.
func IssuedHere(path, secret string) (bool, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- path is this computer's token registry.
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var file tokensFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return false, err
	}
	hash := hashSecret(secret)
	return slices.ContainsFunc(file.Tokens, func(token Token) bool { return token.TokenHash == hash }), nil
}
