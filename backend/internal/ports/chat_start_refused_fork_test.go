package ports

import (
	"errors"
	"fmt"
	"testing"
)

func TestRefusedChatSettingNamesTheSetting(t *testing.T) {
	technical := errors.New("set ACP session model: Invalid params")
	atStart := &ChatStartRefusedError{Setting: "model", Value: "Sample", Cause: technical}
	if atStart.Error() != technical.Error() || !errors.Is(atStart, technical) {
		t.Fatalf("a refusal at a start reads %q, want its cause's own text and the cause behind it", atStart)
	}
	for name, err := range map[string]error{
		"at a start":     fmt.Errorf("launch reviewer: %w", atStart),
		"with a message": fmt.Errorf("notify reviewer: %w", &ChatSettingRefusedError{Setting: "model", Value: "Sample", Cause: technical}),
	} {
		if setting, value, refused := RefusedChatSetting(err); !refused || setting != "model" || value != "Sample" {
			t.Errorf("%s: got %q %q %v, want the refused model Sample", name, setting, value, refused)
		}
	}
	if setting, value, refused := RefusedChatSetting(technical); refused {
		t.Errorf("another failure counts as the refused setting %q %q", setting, value)
	}
}
