package orchestratorevent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessioncontract"
)

// stall files the alert the worker contract sends for a worker that stayed quiet after its nudge.
func (f *flow) stall(worker domain.SessionID) domain.ReportRecord {
	f.t.Helper()
	f.now = f.now.Add(time.Second)
	rec, err := f.reports.CreateImmediateOnce(f.ctx, reportsvc.CreateInput{
		SessionID: worker, Message: "Stayed idle after one automatic nudge.",
	}, "stall:"+string(worker)+f.now.String())
	if err != nil {
		f.t.Fatal(err)
	}
	return f.get(rec.ID)
}

func TestStallAlertWakesTheOrchestrator(t *testing.T) {
	r := newOutcomeRig(t)
	worker := r.session(domain.KindWorker)

	alert := r.stall(worker)
	if alert.FilterDecision != domain.ReportFilterWake {
		t.Fatalf("stall alert = %s %q, want a wake", alert.FilterDecision, alert.FilterReason)
	}
	r.afterGather()

	if len(r.delivery.sent) != 1 {
		t.Fatalf("submissions = %+v, want the stall wake", r.delivery.sent)
	}
	msg := r.delivery.sent[0].message
	for _, want := range []string{"Why you woke: " + string(worker) + " stopped without reporting.", "Stayed idle after one automatic nudge."} {
		if !strings.Contains(msg, want) {
			t.Fatalf("wake is missing %q:\n%s", want, msg)
		}
	}
}

func TestStallAlertOfAPausedProjectWaitsForTheUnpause(t *testing.T) {
	f := newFlow(t)
	h := f.healthLoop(domain.OrchestratorModeV2)
	worker := f.session(domain.KindWorker)
	f.setPaused(true)

	alert := f.stall(worker)
	f.settle(h)
	f.now = f.now.Add(40 * time.Minute)
	f.settle(h)
	if len(f.delivery.sent) != 0 {
		t.Fatalf("paused orchestrator was woken: %+v", f.delivery.sent)
	}
	if got := f.get(alert.ID); got.DeliveryState != domain.ReportPending || got.FilterReason != domain.ReportHeldPaused {
		t.Fatalf("stall alert = %s %q, want pending and held", got.DeliveryState, got.FilterReason)
	}

	f.setPaused(false)
	f.settle(h)
	if len(f.delivery.sent) != 1 {
		t.Fatalf("unpause wakes = %d, want 1: %+v", len(f.delivery.sent), f.delivery.sent)
	}
	msg := f.delivery.sent[0].message
	for _, want := range []string{"/" + string(worker) + ") stopped without reporting", "Stayed idle after one automatic nudge."} {
		if !strings.Contains(msg, want) {
			t.Fatalf("wake lacks %q:\n%s", want, msg)
		}
	}
}

func TestStallAlertOfAUserStartedTaskDoesNotWake(t *testing.T) {
	f := newFlow(t)
	alert := f.stall(f.userWorker())
	f.wantRidesAlong(alert)
	f.afterGather()
	if len(f.delivery.sent) != 0 {
		t.Fatalf("woke for a task the user started: %+v", f.delivery.sent)
	}
}

// The worker contract escalates a worker here as the app does, so the notification and the delivery are both real.
func TestStallAlertKeepsV1DeliveryAndNotificationWhenV2IsSwitchedOff(t *testing.T) {
	r := newOutcomeRig(t)
	r.mode = domain.OrchestratorModeV1
	deadline := r.now.Add(2 * time.Hour)
	worker, err := r.store.CreateSession(r.ctx, domain.SessionRecord{
		ProjectID: "proj", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		Goal: "Ship the green theme", TimeboxDeadlineAt: &deadline,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: r.now}, CreatedAt: r.now, UpdatedAt: r.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	window := domain.DefaultWorkerContractStallMinutes * time.Minute
	if nudged, err := r.store.RecordSessionContractStallNudge(r.ctx, worker.ID, r.now.Add(window)); err != nil || !nudged {
		t.Fatalf("record nudge: %v %v", nudged, err)
	}
	var notified []ports.NotificationIntent
	var alertID string
	contract := sessioncontract.New(r.store, nil,
		sessioncontract.StallReporterFunc(func(ctx context.Context, id domain.SessionID, key, message string) error {
			rec, err := r.reports.CreateImmediateOnce(ctx, reportsvc.CreateInput{SessionID: id, Message: message}, key)
			alertID = rec.ID
			return err
		}),
		stallNotifier(func(intent ports.NotificationIntent) { notified = append(notified, intent) }),
		sessioncontract.Config{Clock: func() time.Time { return r.now }, Mode: func(context.Context) domain.OrchestratorMode { return r.mode }},
	)

	r.now = r.now.Add(2 * window)
	if got, err := contract.EvaluateSession(r.ctx, worker.ID); err != nil || got.Action != sessioncontract.ActionEscalated {
		t.Fatalf("evaluate = %+v %v, want an escalation", got, err)
	}
	r.runDue()

	if len(notified) != 1 || notified[0].Type != domain.NotificationSessionStalled || notified[0].SessionID != worker.ID {
		t.Fatalf("notifications = %+v, want the one stalled notification", notified)
	}
	id := string(worker.ID)
	want := "Reports since your previous turn:\n\n[information] [" + id + "](ao://sessions/proj/" + id + ")\n" +
		"Worker " + id + " stopped without reporting and remained idle after one automatic nudge."
	if len(r.delivery.sent) != 1 || r.delivery.sent[0].target != string(r.orchestratorID()) || r.delivery.sent[0].message != want {
		t.Fatalf("submissions = %q, want only %q", r.delivery.sent, want)
	}
	if got := r.get(alertID); got.FilterDecision != "" || got.WakeKey != "" || got.DeliveryState != domain.ReportAcknowledged {
		t.Fatalf("stall alert = %+v, want delivered with no V2 decision or wake", got)
	}
	if len(r.alerts) != 0 || len(r.shown) != 0 || len(r.pendingDigestTexts()) != 0 {
		t.Fatalf("V2 spoke under V1: alerts %+v chat %+v digest %v", r.alerts, r.shown, r.pendingDigestTexts())
	}
}

type stallNotifier func(ports.NotificationIntent)

func (n stallNotifier) Notify(_ context.Context, intent ports.NotificationIntent) error {
	n(intent)
	return nil
}
