package sessionmanager

import (
	"regexp"
	"testing"
)

func TestNoOrchestratorIsToldToAnswerReports(t *testing.T) {
	sentenceEnd := regexp.MustCompile(`[.!?](\s+|$)|\n`)
	order := regexp.MustCompile(`(?i)\b(answer|reply to|respond to|acknowledge)\s+` +
		`((each|every|all|any|a|the|their|its|of|incoming|worker|worker's)\s+){0,3}(reports?|status lines?|messages?)\b`)
	negated := regexp.MustCompile(`(?i)(\bnot\b|\bnever\b|\bno\b|n't\b)[^,;:]*$`)
	for _, v2 := range []bool{false, true} {
		for _, chat := range []bool{false, true} {
			prompt := buildSystemPromptText(systemPromptConfig{Role: sessionPromptRoleOrchestrator, V2: v2, Chat: chat, Project: promptProject{ID: "mer"}})
			for _, sentence := range sentenceEnd.Split(prompt, -1) {
				if at := order.FindStringIndex(sentence); at != nil && !negated.MatchString(sentence[:at[0]]) {
					t.Errorf("v2=%v chat=%v: the orchestrator is told to answer reports: %q", v2, chat, sentence)
				}
			}
		}
	}
}
