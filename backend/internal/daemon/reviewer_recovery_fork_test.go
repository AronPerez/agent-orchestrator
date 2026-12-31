package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
)

type recoverySteps struct{ ran []string }

func (s *recoverySteps) RecoverChatReviewers(context.Context) error {
	s.ran = append(s.ran, "recover")
	return errors.New("a host does not answer")
}

func (s *recoverySteps) LookForReleasedReviewers(context.Context) error {
	s.ran = append(s.ran, "look")
	return nil
}

// The service looks for the reviewers it had given up once it has tried to bring
// back the others, also when one of those does not come back.
func TestReviewerRecoveryLooksForReleasedReviewersLast(t *testing.T) {
	steps := &recoverySteps{}
	recoverReviewerChats(t.Context(), steps, steps, slog.New(slog.DiscardHandler))
	if want := []string{"recover", "look"}; !slices.Equal(steps.ran, want) {
		t.Fatalf("ran %q, want %q", steps.ran, want)
	}
}
