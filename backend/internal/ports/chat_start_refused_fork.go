package ports

import "github.com/aoagents/agent-orchestrator/backend/internal/errors"

// ChatStartRefusedError is a setting the agent refused while its chat started.
// It reads as its cause: ChatSettingRefusedError's words are about a message.
type ChatStartRefusedError struct {
	Setting string // as in ChatSettingRefusedError
	Value   string // the name the app shows
	Cause   error
}

func (e *ChatStartRefusedError) Error() string { return e.Cause.Error() }

func (e *ChatStartRefusedError) Unwrap() error { return e.Cause }

// RefusedChatSetting returns the setting and value an agent refused, at its chat's
// start or with a message.
func RefusedChatSetting(err error) (setting, value string, refused bool) {
	var atStart *ChatStartRefusedError
	if errors.As(err, &atStart) {
		return atStart.Setting, atStart.Value, true
	}
	var withMessage *ChatSettingRefusedError
	if errors.As(err, &withMessage) {
		return withMessage.Setting, withMessage.Value, true
	}
	return "", "", false
}
