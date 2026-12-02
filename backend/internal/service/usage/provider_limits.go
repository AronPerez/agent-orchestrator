package usage

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Provider limits are cached the way saved accounts' limits are: five minutes
// for an answer, and one to five minutes, doubling, for a check that failed.
const (
	providerLimitsFreshFor    = 5 * time.Minute
	providerLimitsRetryFailed = time.Minute
)

// ProviderLimitsSource reads the limits of a harness's own sign-in.
type ProviderLimitsSource interface {
	ReadLimits(context.Context) domain.ProviderLimits
}

// ProviderLimitsReader caches the limits of a harness AO keeps no accounts for.
type ProviderLimitsReader struct {
	source ProviderLimitsSource
	now    func() time.Time

	// mu holds one read at a time; reads counts the finished ones, so a caller
	// that waited for a read takes its answer.
	mu       sync.Mutex
	reads    atomic.Uint64
	last     domain.ProviderLimits
	at       time.Time
	failures int
}

// NewProviderLimitsReader constructs a reader over source.
func NewProviderLimitsReader(source ProviderLimitsSource) *ProviderLimitsReader {
	return &ProviderLimitsReader{source: source, now: time.Now}
}

// Limits returns each such harness's limits. refresh reads again even when the
// last answer is fresh; a source that asked to stop is never read again.
func (r *ProviderLimitsReader) Limits(ctx context.Context, refresh bool) []domain.ProviderLimits {
	seen := r.reads.Load()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reads.Load() == seen && r.due(refresh) {
		r.read(ctx)
	}
	return []domain.ProviderLimits{r.last}
}

// due reports whether the source should be read again.
func (r *ProviderLimitsReader) due(refresh bool) bool {
	if r.last.Stop {
		return false
	}
	return r.reads.Load() == 0 || refresh || r.now().Sub(r.at) >= r.reuseFor()
}

func (r *ProviderLimitsReader) reuseFor() time.Duration {
	switch {
	case r.last.RetryAfter > 0:
		return r.last.RetryAfter
	case r.last.State == domain.ProviderLimitsOK:
		return providerLimitsFreshFor
	case r.last.State == domain.ProviderLimitsUnavailable:
		return min(providerLimitsFreshFor, providerLimitsRetryFailed<<min(r.failures-1, 8))
	}
	// Signed out, not installed and the like are cheap to ask about again.
	return providerLimitsRetryFailed
}

func (r *ProviderLimitsReader) read(ctx context.Context) {
	// A closed request says nothing about the sign-in, and the source bounds
	// its own run.
	next := r.source.ReadLimits(context.WithoutCancel(ctx))
	if next.State == domain.ProviderLimitsUnavailable {
		r.failures++
		if len(r.last.Windows) > 0 {
			next.Windows, next.FetchedAt = r.last.Windows, r.last.FetchedAt
		}
	} else {
		r.failures = 0
	}
	r.last, r.at = next, r.now()
	r.reads.Add(1)
}
