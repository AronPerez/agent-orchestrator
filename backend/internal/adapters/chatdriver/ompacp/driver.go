// Package ompacp binds the user's own OMP installation to AO's reusable ACP
// Chat transport.
package ompacp

import (
	"context"
	"log/slog"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/omp"
	acpdriver "github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/nativeacp"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// New launches `omp acp` from the exact binary resolved by the existing OMP
// agent plugin. OMP keeps filesystem and terminal execution in its own process;
// AO advertises neither ACP client capability and receives only typed session
// updates and permission requests.
func New(plugin nativeacp.Plugin, log *slog.Logger) ports.ChatDriver {
	return newDriver(plugin, versionProbe, log)
}

func newDriver(plugin nativeacp.Plugin, probe nativeacp.VersionProbe, log *slog.Logger) ports.ChatDriver {
	return nativeacp.New(plugin, nativeacp.Config{
		Harness: domain.HarnessOMP,
		// Subagents arrive as the task tool's progress; see subagents.go.
		RewriteUpdates: newSubagentRewriter,
		HideCommand:    hiddenCommands,
		Capabilities: ports.ChatCapabilities{
			ports.ChatCapabilityUsage: true,
			ports.ChatCapabilityDiffs: true,
			ports.ChatCapabilityPlans: true,
		},
		Configure:            configure,
		SessionOptions:       sessionOptions,
		ValidateTurnSettings: validateTurnSettings,
		VersionProbe:         probe,
	}, log)
}

func configure(_ context.Context, cfg acpdriver.LaunchConfig) ([]string, map[string]string, error) {
	args := []string{"acp"}
	if model := strings.TrimSpace(cfg.Model); model != "" {
		args = append(args, "--model", model)
	}
	if prompt := strings.TrimSpace(cfg.SystemPrompt); prompt != "" {
		args = append(args, "--append-system-prompt", prompt)
	}
	omp.AppendApprovalModeFlag(&args, cfg.Permissions)
	return args, nil, nil
}

func sessionOptions(settings ports.ChatTurnSettings) []acpdriver.SessionOption {
	options := make([]acpdriver.SessionOption, 0, 2)
	if model := strings.TrimSpace(settings.Model); model != "" {
		options = append(options, acpdriver.SessionOption{ID: "model", Value: model})
	}
	if effort := strings.TrimSpace(settings.Effort); effort != "" {
		// OMP ACP exposes its thinking-level config as option id "thinking"
		// (category: thought_level). The option id — not the category — is what
		// ACP session/update takes. Sending the category name ("thought_level")
		// or a generic key ("effort") triggers "Unknown ACP config option".
		//
		// OMP does not answer invalid params for a level the model lacks: it
		// moves a level it knows to one the model has, and answers an internal
		// error for a word it does not know. Such a word can reach OMP, because
		// a launch forwards a requested level when AO's saved model list cannot
		// confirm it. Only that error is skipped, so the chat runs at the
		// model's own level; the option is not Optional, and any other refusal
		// still fails. The text is OMP 19.8.12's.
		options = append(options, acpdriver.SessionOption{
			ID: "thinking", Value: effort, SkipInternalError: "Unknown ACP thinking level:",
		})
	}
	if len(options) == 0 {
		return nil
	}
	return options
}

func validateTurnSettings(initial ports.PermissionMode, settings ports.ChatTurnSettings) error {
	if settings.Approval == "" || omp.ApprovalMode(settings.Approval) == omp.ApprovalMode(initial) {
		return nil
	}
	return errors.Errorf("%w: OMP ACP approval mode is fixed at process launch (%s); restart Chat to change it to %s",
		acpdriver.ErrACPSetterUnsupported, omp.ApprovalMode(initial), omp.ApprovalMode(settings.Approval))
}
