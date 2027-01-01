package acp

import (
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// settingRefusal marks the setting a turn was refused on. It reads as its cause.
type settingRefusal struct {
	id, value string
	err       error
}

func (e *settingRefusal) Error() string { return e.err.Error() }

func (e *settingRefusal) Unwrap() error { return e.err }

// settingSignIn marks a setting the agent wants a sign-in for. It reads as its cause.
type settingSignIn struct{ error }

func (e settingSignIn) Unwrap() []error { return []error{ports.ErrChatAuthRequired, e.error} }

// answeredRefusal marks err only when the agent answered that the value is invalid, or
// that it needs a sign-in first.
func answeredRefusal(id, value string, err error) error {
	if isACPAuthRequired(err) {
		return settingSignIn{err}
	}
	if !isACPInvalidParams(err) {
		return err
	}
	return &settingRefusal{id: id, value: value, err: err}
}

// plainRefusal words a refused effort, model or permission setting for the user.
func (c *conversation) plainRefusal(settings ports.ChatTurnSettings, err error) error {
	refused := c.refusedSetting(settings, err)
	if refused == nil {
		return err
	}
	return errors.WithStack(refused)
}

// startRefusal marks err with the setting the chat's start was refused on.
func (c *conversation) startRefusal(settings ports.ChatTurnSettings, err error) error {
	refused := c.refusedSetting(settings, err)
	if refused == nil {
		return err
	}
	return &ports.ChatStartRefusedError{Setting: refused.Setting, Value: refused.Value, Cause: err}
}

// refusedSetting names the effort, model or permission setting err refused, or nil.
func (c *conversation) refusedSetting(settings ports.ChatTurnSettings, err error) *ports.ChatSettingRefusedError {
	var refusal *settingRefusal
	if !errors.As(err, &refusal) {
		return nil
	}
	refused := &ports.ChatSettingRefusedError{Value: c.choiceName(refusal.id, refusal.value), Cause: err}
	switch refusal.id {
	case "model":
		refused.Setting = "model"
	case "effort", "thought_level", "reasoning_effort", "reasoning", "thinking", "thinking_level":
		refused.Setting = "effort"
		if refused.Value == "" || refused.Value == refusal.value {
			refused.Value = effortName(refusal.value)
		}
	case "mode", "permissions-mode", "allow_all":
		refused.Setting = "permission"
		// Only the mode list is what the app's picker shows. The other two
		// options carry the agent's own words for an approval policy.
		if refusal.id != "mode" || refused.Value == "" || strings.EqualFold(refused.Value, "default") {
			refused.Value = c.approvalName(settings.Approval)
		}
	default:
		return nil
	}
	if refused.Value == "" {
		refused.Value = refusal.value
	}
	return refused
}

// choiceName is the name the session's catalog shows for a value, or "".
func (c *conversation) choiceName(id, value string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, option := range c.configOptions {
		if option.ID != id {
			continue
		}
		for _, choice := range option.Choices {
			if choice.Value == value {
				return strings.TrimSpace(choice.Name)
			}
		}
	}
	return ""
}

// effortName and approvalName match the labels in the app's pickers.
func effortName(value string) string {
	switch level := strings.ToLower(strings.TrimSpace(value)); level {
	case "":
		return ""
	case "xhigh", "extra-high":
		return "Extra high"
	default:
		return strings.ToUpper(level[:1]) + level[1:]
	}
}

func (c *conversation) approvalName(requested ports.PermissionMode) string {
	if requested == "" {
		c.mu.Lock()
		requested = c.permissionMode
		c.mu.Unlock()
	}
	agy := c.harness == domain.HarnessAgy
	switch ports.NormalizePermissionMode(requested) {
	case ports.PermissionModeAcceptEdits:
		return "Accept edits"
	case ports.PermissionModeAuto:
		return "Auto-approve"
	case ports.PermissionModeBypassPermissions:
		if agy {
			return "Auto-approve"
		}
		return "Bypass permissions"
	default:
		if agy {
			return "Ask for approval"
		}
		return "Use agent permissions"
	}
}
