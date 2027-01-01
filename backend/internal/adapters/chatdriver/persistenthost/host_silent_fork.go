package persistenthost

import (
	"context"
	"net"
	"syscall"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// labelledError is err with a port's label that errors.Is finds. It still reads as err.
type labelledError struct {
	err, label error
}

func (e *labelledError) Error() string        { return e.err.Error() }
func (e *labelledError) Unwrap() error        { return e.err }
func (e *labelledError) Is(target error) bool { return target == e.label } //nolint:errorlint // The label itself.

// labelSilence labels err with ports.ErrChatHostSilent when a host gave no answer at
// all. ctx is the caller's: one it gave up says nothing about the host.
func labelSilence(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	var network net.Error
	timedOut := errors.As(err, &network) && network.Timeout()
	if !timedOut && !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	return &labelledError{err: err, label: ports.ErrChatHostSilent}
}

// LabelRestartRequired labels err with ports.ErrChatRestartRequired when
// OnlyRestartRequired. A redacted error has no chain left to walk, so label it first.
func LabelRestartRequired(err error) error {
	if !OnlyRestartRequired(err) {
		return err
	}
	return &labelledError{err: err, label: ports.ErrChatRestartRequired}
}
