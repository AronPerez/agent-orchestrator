package usage

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type fakeLimitsSource struct {
	mu    sync.Mutex
	next  domain.ProviderLimits
	reads int
	// hold, when set, keeps a read running until it is closed.
	hold    chan struct{}
	ctxErrs []error
}

func (f *fakeLimitsSource) ReadLimits(ctx context.Context) domain.ProviderLimits {
	f.mu.Lock()
	f.reads++
	next, hold := f.next, f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	f.ctxErrs = append(f.ctxErrs, ctx.Err())
	f.mu.Unlock()
	return next
}

func (f *fakeLimitsSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

type limitsClock struct{ at time.Time }

func (c *limitsClock) now() time.Time          { return c.at }
func (c *limitsClock) advance(d time.Duration) { c.at = c.at.Add(d) }

func newLimitsReader(next domain.ProviderLimits) (*ProviderLimitsReader, *fakeLimitsSource, *limitsClock) {
	source := &fakeLimitsSource{next: next}
	clock := &limitsClock{at: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	reader := NewProviderLimitsReader(source)
	reader.now = clock.now
	return reader, source, clock
}

func okLimits(at time.Time) domain.ProviderLimits {
	return domain.ProviderLimits{
		Harness: domain.HarnessAgy, State: domain.ProviderLimitsOK, FetchedAt: &at,
		Windows: []domain.AgentAccountLimitWindow{{ID: "gemini-5h", UsedPercent: 10}},
	}
}

func readLimits(t *testing.T, reader *ProviderLimitsReader, refresh bool) domain.ProviderLimits {
	t.Helper()
	got := reader.Limits(context.Background(), refresh)
	if len(got) != 1 {
		t.Fatalf("providers = %+v", got)
	}
	return got[0]
}

func TestProviderLimitsReusesAReadingForFiveMinutes(t *testing.T) {
	reader, source, clock := newLimitsReader(okLimits(time.Time{}))
	readLimits(t, reader, false)
	clock.advance(4 * time.Minute)
	readLimits(t, reader, false)
	if source.count() != 1 {
		t.Fatalf("reads = %d", source.count())
	}
	readLimits(t, reader, true)
	if source.count() != 2 {
		t.Fatalf("a refresh did not read: %d", source.count())
	}
	clock.advance(5*time.Minute + time.Second)
	readLimits(t, reader, false)
	if source.count() != 3 {
		t.Fatalf("a stale reading was reused: %d", source.count())
	}
}

func TestProviderLimitsKeepsTheLastNumbersThroughFailuresAndBacksOff(t *testing.T) {
	first := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	reader, source, clock := newLimitsReader(okLimits(first))
	readLimits(t, reader, false)
	source.next = domain.ProviderLimits{Harness: domain.HarnessAgy, State: domain.ProviderLimitsUnavailable, Problem: "offline", Windows: []domain.AgentAccountLimitWindow{}}

	clock.advance(6 * time.Minute)
	got := readLimits(t, reader, false)
	if got.State != domain.ProviderLimitsUnavailable || got.Problem != "offline" || len(got.Windows) != 1 || got.FetchedAt == nil || !got.FetchedAt.Equal(first) {
		t.Fatalf("%+v", got)
	}
	// One minute after the first failure, two after the second.
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		reads := source.count()
		clock.advance(wait - time.Second)
		readLimits(t, reader, false)
		if source.count() != reads {
			t.Fatalf("read again before %s", wait)
		}
		clock.advance(2 * time.Second)
		if got := readLimits(t, reader, false); source.count() != reads+1 || len(got.Windows) != 1 {
			t.Fatalf("after %s: reads %d -> %d, %+v", wait, reads, source.count(), got)
		}
	}
}

func TestProviderLimitsDropsNumbersOnceSignedOut(t *testing.T) {
	reader, source, _ := newLimitsReader(okLimits(time.Time{}))
	readLimits(t, reader, false)
	source.next = domain.ProviderLimits{Harness: domain.HarnessAgy, State: domain.ProviderLimitsSignedOut, Windows: []domain.AgentAccountLimitWindow{}}
	if got := readLimits(t, reader, true); len(got.Windows) != 0 || got.FetchedAt != nil {
		t.Fatalf("another sign-in's numbers were kept: %+v", got)
	}
}

func TestProviderLimitsHonoursTheSourcesWaitAndStop(t *testing.T) {
	reader, source, clock := newLimitsReader(domain.ProviderLimits{State: domain.ProviderLimitsSignedOut, RetryAfter: 30 * time.Minute})
	readLimits(t, reader, false)
	clock.advance(29 * time.Minute)
	readLimits(t, reader, false)
	if source.count() != 1 {
		t.Fatalf("read again before the asked wait: %d", source.count())
	}
	source.next = domain.ProviderLimits{State: domain.ProviderLimitsUnsupported, Stop: true}
	readLimits(t, reader, true)
	clock.advance(24 * time.Hour)
	readLimits(t, reader, false)
	if got := readLimits(t, reader, true); source.count() != 2 || !got.Stop {
		t.Fatalf("a stopped source was read again: %d %+v", source.count(), got)
	}
}

func TestProviderLimitsRunsOneReadAtATimeThatOutlivesItsCaller(t *testing.T) {
	reader, source, _ := newLimitsReader(okLimits(time.Time{}))
	source.hold = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { reader.Limits(ctx, true) })
	}
	for source.count() == 0 {
		time.Sleep(time.Millisecond)
	}
	// Let the other callers reach the reader while the first read is running.
	time.Sleep(20 * time.Millisecond)
	cancel()
	close(source.hold)
	wg.Wait()

	if source.count() != 1 {
		t.Fatalf("reads = %d", source.count())
	}
	if source.ctxErrs[0] != nil {
		t.Fatalf("a closed request cancelled the read: %v", source.ctxErrs[0])
	}
}
