package domain

import (
	"testing"
	"time"
)

func TestAgentAccountLimitsFullUntil(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	later, latest, past := now.Add(time.Hour), now.Add(48*time.Hour), now.Add(-time.Minute)
	window := func(scope string, used float64, resets *time.Time) AgentAccountLimitWindow {
		return AgentAccountLimitWindow{Scope: scope, UsedPercent: used, ResetsAt: resets}
	}
	for _, test := range []struct {
		name   string
		limits AgentAccountLimits
		model  string
		full   bool
		resets *time.Time
	}{
		{name: "nothing read", limits: AgentAccountLimits{}},
		{name: "room left", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("", 99, &later)}}},
		{name: "account-wide limit used", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("", 100, &later)}}, full: true, resets: &later},
		{name: "waits for the last reset", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("", 100, &latest), window("", 100, &later)}}, full: true, resets: &latest},
		{name: "unknown reset", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("", 100, &later), window("", 100, nil)}}, full: true},
		{name: "already reset", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("", 100, &past)}}},
		{name: "this model's limit", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("Fable", 100, &later)}}, model: "claude-fable-5-2", full: true, resets: &later},
		{name: "another model's limit", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("Fable", 100, &later)}}, model: "claude-sonnet-5-5"},
		{name: "no model named", limits: AgentAccountLimits{Windows: []AgentAccountLimitWindow{window("Fable", 100, &later)}}},
		{name: "provider says reached", limits: AgentAccountLimits{ReachedScopes: []string{""}}, full: true},
		// A reached flag is as old as its reading: a stale one lapses with the window it was about.
		{name: "fresh reading, reached past the window's reset", limits: AgentAccountLimits{FetchedAt: now.Add(-time.Minute), ReachedScopes: []string{""}, Windows: []AgentAccountLimitWindow{window("", 40, &past)}}, full: true},
		{name: "stale reading, reached past the window's reset", limits: AgentAccountLimits{FetchedAt: now.Add(-time.Hour), ReachedScopes: []string{""}, Windows: []AgentAccountLimitWindow{window("", 40, &past)}}},
		{name: "reached, window since reset", limits: AgentAccountLimits{ReachedScopes: []string{""}, Windows: []AgentAccountLimitWindow{window("", 100, &past), window("", 40, &latest)}}},
		{name: "reached below 100, fullest window still open", limits: AgentAccountLimits{ReachedScopes: []string{""}, Windows: []AgentAccountLimitWindow{window("", 30, &past), window("", 99, &latest)}}, full: true},
		{name: "reached, reset unknown", limits: AgentAccountLimits{ReachedScopes: []string{""}, Windows: []AgentAccountLimitWindow{window("", 99, nil)}}, full: true},
		{name: "another scope's reset does not lift it", limits: AgentAccountLimits{ReachedScopes: []string{""}, Windows: []AgentAccountLimitWindow{window("Fable", 100, &past)}}, model: "claude-fable-5-2", full: true},
	} {
		resets, full := test.limits.FullUntil(AgentAccountProviderClaude, test.model, now)
		if full != test.full || (resets == nil) != (test.resets == nil) || resets != nil && !resets.Equal(*test.resets) {
			t.Errorf("%s: FullUntil = %v, %v; want %v, %v", test.name, resets, full, test.resets, test.full)
		}
	}
}
