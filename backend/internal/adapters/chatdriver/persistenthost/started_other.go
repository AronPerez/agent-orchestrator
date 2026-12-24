//go:build !darwin && !linux

package persistenthost

import "context"

// ListStarted lists nothing here. On Windows the chat host's job already ends
// what its agent started.
func ListStarted(context.Context, ArchivedChat) (end func(context.Context) ([]Program, error), left []Program, err error) {
	return func(context.Context) ([]Program, error) { return nil, nil }, nil, nil
}
