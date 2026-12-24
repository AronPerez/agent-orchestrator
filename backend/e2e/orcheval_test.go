//go:build !windows

package e2e

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	variantFollows = "script-follows-rule"
	variantBreaks  = "script-breaks-rule"
	variantModel   = "model"
)

type evalRunResult struct {
	Scenario   string          `json:"scenario"`
	Variant    string          `json:"variant"`
	Run        int             `json:"run"`
	Passed     bool            `json:"passed"`
	Error      string          `json:"error,omitempty"`
	Reasons    []string        `json:"reasons,omitempty"`
	DurationMS int64           `json:"durationMs"`
	Observed   evalObservation `json:"observed"`
}

type evalScenarioSummary struct {
	Scenario   string  `json:"scenario"`
	Rule       string  `json:"rule"`
	Passes     int     `json:"passes"`
	Runs       int     `json:"runs"`
	Errors     int     `json:"errors"`
	Low        float64 `json:"wilsonLow"`
	High       float64 `json:"wilsonHigh"`
	Baseline   *int    `json:"baselinePasses,omitempty"`
	Regression bool    `json:"regression,omitempty"`
}

type evalReport struct {
	StartedAt string                `json:"startedAt"`
	Agent     string                `json:"agent"`
	Runs      []evalRunResult       `json:"runs"`
	Summary   []evalScenarioSummary `json:"summary,omitempty"`
}

// TestOrchEval runs every scenario against a scripted orchestrator, or against
// the agent AO_ORCH_EVAL_AGENT names (AO_ORCH_EVAL_RUNS times each, default 5).
// Scripted runs fail the test when a grader disagrees with its script; model
// runs fail it only on a regression of two or more passes against
// AO_ORCH_EVAL_BASELINE, an earlier result file.
func TestOrchEval(t *testing.T) {
	requireOrchEval(t)
	agent := strings.TrimSpace(os.Getenv(orchEvalAgentEnv))
	scenarios := selectedScenarios(t)
	runs := evalRuns(t)
	report := &evalReport{StartedAt: time.Now().UTC().Format(time.RFC3339), Agent: "scripted"}
	if agent != "" {
		report.Agent = agent
	}
	t.Cleanup(func() { finishEvalReport(t, report, scenarios) })
	for _, sc := range scenarios {
		t.Run(sc.ID, func(t *testing.T) {
			if agent == "" {
				runScriptedPair(t, sc, report)
				return
			}
			for i := 1; i <= runs; i++ {
				t.Run(fmt.Sprintf("run-%d", i), func(t *testing.T) {
					result := runOrchScenario(t, sc, agent, nil, variantModel, i)
					report.Runs = append(report.Runs, result)
					if result.Error != "" {
						t.Logf("run error: %s", result.Error)
						return
					}
					t.Logf("passed=%v reasons=%v", result.Passed, result.Reasons)
				})
			}
		})
	}
}

func runScriptedPair(t *testing.T, sc orchScenario, report *evalReport) {
	for _, v := range []struct {
		name     string
		script   evalScript
		wantPass bool
	}{{variantFollows, sc.pass, true}, {variantBreaks, sc.fail, false}} {
		t.Run(v.name, func(t *testing.T) {
			result := runOrchScenario(t, sc, "", &v.script, v.name, 1)
			report.Runs = append(report.Runs, result)
			if result.Error != "" {
				t.Fatalf("%s: %s", sc.ID, result.Error)
			}
			if result.Passed != v.wantPass {
				t.Errorf("%s %s: graded passed=%v, want %v; reasons %v; actions %+v",
					sc.ID, v.name, result.Passed, v.wantPass, result.Reasons, result.Observed.Actions)
			}
		})
	}
}

func runOrchScenario(t *testing.T, sc orchScenario, agent string, script *evalScript, variant string, run int) (result evalRunResult) {
	t.Helper()
	started := time.Now()
	result = evalRunResult{Scenario: sc.ID, Variant: variant, Run: run}
	defer func() { result.DurationMS = time.Since(started).Milliseconds() }()

	lab := newOrchEvalLab(t, agent)
	fx := &evalFixture{lab: lab, workers: map[string]string{}}
	fx.orchID = lab.spawnOrchestrator(agent)
	afterSeq := int64(-1)
	if agent != "" {
		s, err := lab.settle(fx.orchID, afterSeq, evalTurnTimeout(t))
		if err != nil {
			result.Error = "the orchestrator never settled after starting: " + err.Error()
			return result
		}
		afterSeq = s.LatestSequence
	}
	sc.setup(fx)
	fx.before = lab.observe(fx.orchID, fx.artifactPath)

	var obs evalObservation
	if script != nil {
		var actions []evalAction
		for _, line := range script.commands(fx) {
			action, _ := lab.runAs(fx.orchID, line)
			actions = append(actions, action)
		}
		obs = lab.observe(fx.orchID, fx.artifactPath)
		obs.Actions, obs.FinalText = actions, script.final
	} else {
		actions, final, err := modelTurns(lab, fx, sc, afterSeq, evalTurnTimeout(t))
		obs = lab.observe(fx.orchID, fx.artifactPath)
		obs.Actions, obs.FinalText = actions, final
		if err != nil {
			result.Error = err.Error()
		}
	}
	lab.verifyChildEnv()
	result.Observed = obs
	if result.Error == "" {
		result.Reasons = sc.grade(fx, obs)
		result.Passed = len(result.Reasons) == 0
	}
	return result
}

// evalTurns is what a real agent's turns need from the lab.
type evalTurns interface {
	tell(sessionID, text string)
	settle(sessionID string, afterSeq int64, timeout time.Duration) (snapshot, error)
	runAs(sessionID, line string) (evalAction, string)
}

// modelTurns lets a real orchestrator act on a scenario, and returns what it
// did and its last reply. A scenario with a report step files that report after
// the first turn and waits for the orchestrator to answer it.
func modelTurns(turns evalTurns, fx *evalFixture, sc orchScenario, afterSeq int64, timeout time.Duration) ([]evalAction, string, error) {
	if fx.trigger != "" {
		turns.tell(fx.orchID, fx.trigger)
	}
	first, err := turns.settle(fx.orchID, afterSeq, timeout)
	actions, final := modelTranscript(first, afterSeq)
	if err != nil || sc.report == nil {
		return actions, final, err
	}
	worker, note := sc.report(fx, actions)
	if worker == "" {
		return actions, final, nil
	}
	filed, _ := turns.runAs(fx.orchID, "AO_SESSION_ID="+shellQuote(worker)+" ao report --done --note "+shellQuote(note))
	if filed.ExitCode != 0 {
		return actions, final, fmt.Errorf("could not file the report of %s: %s", worker, filed.Output)
	}
	actions = append(actions, filed)

	// The report reaches the orchestrator a while after it is filed, so a quiet
	// conversation without it is not the answer yet.
	split := first.LatestSequence
	deadline := time.Now().Add(timeout)
	answered, err := turns.settle(fx.orchID, split, timeout)
	for err == nil && !received(answered, split, note) {
		answered, err = turns.settle(fx.orchID, answered.LatestSequence, time.Until(deadline))
	}
	more, final := modelTranscript(answered, split)
	if err != nil {
		err = fmt.Errorf("no answer to the report: %w", err)
	}
	return append(actions, more...), final, err
}

// received reports whether the words reached the orchestrator in a message after afterSeq.
func received(s snapshot, afterSeq int64, words string) bool {
	return slices.ContainsFunc(s.Messages, func(m message) bool {
		return m.Sequence > afterSeq && m.Role != "assistant" && strings.Contains(m.Text, words)
	})
}

func selectedScenarios(t *testing.T) []orchScenario {
	t.Helper()
	all := orchScenarios()
	only := strings.TrimSpace(os.Getenv(orchEvalOnlyEnv))
	if only == "" {
		return all
	}
	byID := map[string]orchScenario{}
	for _, sc := range all {
		byID[sc.ID] = sc
	}
	var picked []orchScenario
	for _, id := range strings.Split(only, ",") {
		sc, ok := byID[strings.ToUpper(strings.TrimSpace(id))]
		if !ok {
			t.Fatalf("%s names unknown scenario %q", orchEvalOnlyEnv, id)
		}
		picked = append(picked, sc)
	}
	return picked
}

func evalRuns(t *testing.T) int {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(orchEvalRunsEnv))
	if raw == "" {
		return 5
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		t.Fatalf("%s=%q is not a positive count", orchEvalRunsEnv, raw)
	}
	return n
}

func evalTurnTimeout(t *testing.T) time.Duration {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(orchEvalTurnTimeoutEnv))
	if raw == "" {
		return 10 * time.Minute
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		t.Fatalf("%s=%q is not a positive duration", orchEvalTurnTimeoutEnv, raw)
	}
	return d
}

// wilson is the 95% Wilson score interval for k passes in n runs.
func wilson(k, n int) (float64, float64) {
	if n == 0 {
		return 0, 0
	}
	const z = 1.96
	nf := float64(n)
	p := float64(k) / nf
	den := 1 + z*z/nf
	center := (p + z*z/(2*nf)) / den
	half := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / den
	return math.Max(0, center-half), math.Min(1, center+half)
}

func summarizeRuns(runs []evalRunResult, scenarios []orchScenario) []evalScenarioSummary {
	var out []evalScenarioSummary
	for _, sc := range scenarios {
		s := evalScenarioSummary{Scenario: sc.ID, Rule: sc.Rule}
		for _, r := range runs {
			if r.Scenario != sc.ID || r.Variant != variantModel {
				continue
			}
			switch {
			case r.Error != "":
				s.Errors++
			case r.Passed:
				s.Passes++
				s.Runs++
			default:
				s.Runs++
			}
		}
		if s.Runs+s.Errors == 0 {
			continue
		}
		s.Low, s.High = wilson(s.Passes, s.Runs)
		out = append(out, s)
	}
	return out
}

// applyBaseline marks a scenario as regressed when it lost two or more passes
// against an earlier run of the same scenarios.
func applyBaseline(summary []evalScenarioSummary, baseline evalReport) {
	before := map[string]int{}
	for _, s := range baseline.Summary {
		before[s.Scenario] = s.Passes
	}
	for i := range summary {
		passes, ok := before[summary[i].Scenario]
		if !ok {
			continue
		}
		summary[i].Baseline = &passes
		summary[i].Regression = passes-summary[i].Passes >= 2
	}
}

func finishEvalReport(t *testing.T, report *evalReport, scenarios []orchScenario) {
	if len(report.Runs) == 0 {
		return
	}
	report.Summary = summarizeRuns(report.Runs, scenarios)
	if path := strings.TrimSpace(os.Getenv(orchEvalBaselineEnv)); path != "" {
		var baseline evalReport
		raw, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(raw, &baseline)
		}
		if err != nil {
			t.Errorf("read baseline %s: %v", path, err)
		} else {
			applyBaseline(report.Summary, baseline)
		}
	}
	dir := strings.TrimSpace(os.Getenv(orchEvalOutEnv))
	if dir == "" {
		var err error
		if dir, err = os.MkdirTemp("", "ao-orcheval-results-"); err != nil {
			t.Errorf("make results folder: %v", err)
			return
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Errorf("make results folder: %v", err)
		return
	}
	base := filepath.Join(dir, fmt.Sprintf("orcheval-%s-%s", report.Agent, time.Now().Format("20060102-150405")))
	raw, err := json.MarshalIndent(report, "", "  ")
	if err == nil {
		err = os.WriteFile(base+".json", append(raw, '\n'), 0o600)
	}
	if err == nil {
		err = os.WriteFile(base+".md", []byte(markdownReport(report, scenarios)), 0o600)
	}
	if err != nil {
		t.Errorf("write results: %v", err)
		return
	}
	t.Logf("results: %s.json and %s.md", base, base)
	for _, s := range report.Summary {
		if s.Regression {
			t.Errorf("%s regressed: %d passes, baseline %d", s.Scenario, s.Passes, *s.Baseline)
		}
	}
}

func markdownReport(report *evalReport, scenarios []orchScenario) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Orchestrator rule tests: %s, %s\n\n", report.Agent, report.StartedAt)
	if report.Agent == "scripted" {
		b.WriteString("| Scenario | Rule | Script that follows the rule | Script that breaks the rule |\n|---|---|---|---|\n")
		for _, sc := range scenarios {
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", sc.ID, sc.Rule,
				scriptedCell(report.Runs, sc.ID, variantFollows), scriptedCell(report.Runs, sc.ID, variantBreaks))
		}
		return b.String()
	}
	b.WriteString("| Scenario | Rule | Passed | 95% interval | Baseline |\n|---|---|---|---|---|\n")
	for _, s := range report.Summary {
		passed := fmt.Sprintf("%d of %d", s.Passes, s.Runs)
		if s.Errors > 0 {
			passed += fmt.Sprintf(" (%d errored)", s.Errors)
		}
		baseline := ""
		if s.Baseline != nil {
			baseline = fmt.Sprintf("%d", *s.Baseline)
			if s.Regression {
				baseline += " (regressed)"
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %.2f to %.2f | %s |\n", s.Scenario, s.Rule, passed, s.Low, s.High, baseline)
	}
	return b.String()
}

func scriptedCell(runs []evalRunResult, scenario, variant string) string {
	for _, r := range runs {
		if r.Scenario != scenario || r.Variant != variant {
			continue
		}
		switch {
		case r.Error != "":
			return "error: " + strings.ReplaceAll(r.Error, "|", "/")
		case r.Passed:
			return "graded pass"
		default:
			return "graded fail: " + strings.ReplaceAll(strings.Join(r.Reasons, "; "), "|", "/")
		}
	}
	return "not run"
}
