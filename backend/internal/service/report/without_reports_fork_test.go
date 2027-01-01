package report_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/orchestratorevent"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/report"
)

const (
	repliesNote = domain.BotRepliesLead + "\n\nBo: the build broke\n\nWhat's new:\n- a faster login"
	reposNote   = "Your repos now: api."
)

var mentionNote = domain.MentionNote([]string{"Bo"}, []string{"Bo"}, nil)

func batchOf(records ...domain.ReportRecord) report.PreparedBatch {
	for i := range records {
		records[i].ID, records[i].SessionID, records[i].ProjectID = "report", "worker", "p"
		records[i].State, records[i].SessionDisplayName = domain.ReportDone, "Fix login"
	}
	return report.PreparedBatch{ID: "batch", Reports: records}
}

// asReports and asNews are the two ways reports go along with a typed message.
func asReports(_ *testing.T, batch report.PreparedBatch) string { return batch.Render() }

func asNews(t *testing.T, batch report.PreparedBatch) string {
	t.Helper()
	outcomes := orchestratorevent.NewOutcomes(orchestratorevent.OutcomeDeps{
		Mode: func(context.Context) domain.OrchestratorMode { return domain.OrchestratorModeV2 },
	})
	wake, ok := outcomes.ComposeWake(context.Background(), report.WakeInput{ProjectID: "p", UserTurn: true, Batch: batch})
	if !ok {
		t.Fatal("nothing composed")
	}
	return wake.Text
}

// blockOf is the hidden block of a message that was given parts, one by one.
func blockOf(parts ...string) string {
	block := ""
	for _, part := range parts {
		block = report.AppendNoteToUserMessage(block, part)
	}
	return block
}

func TestWithoutReportsLeavesOnlyTheNotes(t *testing.T) {
	own := domain.ReportRecord{Note: "tests pass"}
	users := domain.ReportRecord{Note: "docs are up", FilterReason: domain.ReportReasonUserStarted}
	batches := map[string]report.PreparedBatch{
		"a report":                     batchOf(own),
		"one of a task the user began": batchOf(users),
		"both":                         batchOf(own, users),
		"one of several lines":         batchOf(domain.ReportRecord{Note: "tests pass\n\nWhat's new:\n- faster\n\n" + reposNote}),
		"one with a file":              batchOf(domain.ReportRecord{Note: "done", Outputs: []domain.ReportOutput{{Kind: domain.ReportOutputArtifact, Reference: "notes.md"}}}),
	}
	undelivered := batchOf(own)
	undelivered.UndeliveredReports = 2
	batches["one after others were lost"] = undelivered

	notes := map[string][]string{
		"nothing else":        nil,
		"replies":             {repliesNote},
		"a mention":           {mentionNote},
		"replies and mention": {repliesNote, mentionNote},
	}
	for shape, write := range map[string]func(*testing.T, report.PreparedBatch) string{"reports": asReports, "news": asNews} {
		for carried, batch := range batches {
			text := write(t, batch)
			for name, kept := range notes {
				t.Run(shape+", "+carried+", "+name, func(t *testing.T) {
					got := report.WithoutReports(blockOf(append([]string{text}, kept...)...))
					if want := blockOf(kept...); got != want {
						t.Fatalf("left %q, want %q", got, want)
					}
				})
			}
		}
	}
	t.Run("news, repos and replies", func(t *testing.T) {
		both := reposNote + "\n\n" + repliesNote
		got := report.WithoutReports(blockOf(asNews(t, batchOf(own)), both, mentionNote))
		if want := blockOf(both, mentionNote); got != want {
			t.Fatalf("left %q, want %q", got, want)
		}
	})
}

// A report can quote the lead of a note. The real note is the last one.
func TestWithoutReportsFindsTheNoteBehindAQuotedOne(t *testing.T) {
	batch := batchOf(domain.ReportRecord{Note: "the prompt says\n" + domain.BotRepliesLead + "\nand so on"})
	if got, want := report.WithoutReports(blockOf(batch.Render(), repliesNote, mentionNote)), blockOf(repliesNote, mentionNote); got != want {
		t.Fatalf("left %q, want %q", got, want)
	}
}

// A routine's result is its worker's text as it is, so a line of it can look like
// the lead of a note. None of the result may stay.
func TestWithoutReportsTakesARoutinesWholeResult(t *testing.T) {
	batch := batchOf(domain.ReportRecord{Note: "done", RoutineResult: "the log\n" + domain.BotRepliesLead + "\n\nBo: from the log"})
	for shape, write := range map[string]func(*testing.T, report.PreparedBatch) string{"reports": asReports, "news": asNews} {
		for name, kept := range map[string][]string{"": nil, " and a mention": {mentionNote}} {
			t.Run(shape+name, func(t *testing.T) {
				got := report.WithoutReports(blockOf(append([]string{write(t, batch)}, kept...)...))
				if want := blockOf(kept...); got != want {
					t.Fatalf("left %q, want %q", got, want)
				}
			})
		}
	}
	t.Run("news and replies", func(t *testing.T) {
		if got, want := report.WithoutReports(blockOf(asNews(t, batch), repliesNote)), blockOf(repliesNote); got != want {
			t.Fatalf("left %q, want %q", got, want)
		}
	})
}

// A message that took over the block of a deleted one has both.
func TestWithoutReportsReadsEverySection(t *testing.T) {
	first, second := batchOf(domain.ReportRecord{Note: "tests pass"}), batchOf(domain.ReportRecord{Note: "ready to merge"})
	for shape, write := range map[string]func(*testing.T, report.PreparedBatch) string{"reports": asReports, "news": asNews} {
		t.Run(shape, func(t *testing.T) {
			got := report.WithoutReports(blockOf(write(t, first), mentionNote, write(t, second), repliesNote))
			if want := blockOf(mentionNote, repliesNote); got != want {
				t.Fatalf("left %q, want %q", got, want)
			}
		})
	}
}

func TestWithoutReportsLeavesABlockWithoutReportsAlone(t *testing.T) {
	for _, block := range []string{"", blockOf(repliesNote), blockOf(reposNote+"\n\n"+repliesNote, mentionNote), "\n\nno block at all"} {
		if got := report.WithoutReports(block); got != block {
			t.Errorf("%q became %q", block, got)
		}
	}
}
