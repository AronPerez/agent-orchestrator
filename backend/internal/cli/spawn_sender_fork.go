package cli

import (
	"cmp"
	"context"
	"os"
	"strings"
)

// briefSender names the session that starts a worker on another computer, whose
// service cannot look it up. It is empty for a person. sourceHostID is this
// computer's id, when the caller already knows it.
func (c *commandContext) briefSender(ctx context.Context, sourceHostID string) (string, *senderHostAPI) {
	session := cmp.Or(c.fromSession, callerSession())
	if session == "" {
		return "", nil
	}
	label, hostID := c.localHost(ctx)
	return cleanSenderName(session + " on " + label), senderOnHost(cmp.Or(sourceHostID, hostID), session)
}

// senderOnHost is session as another computer's service gets it; nil when this computer's id is unknown.
func senderOnHost(hostID, session string) *senderHostAPI {
	if hostID == "" || session == "" {
		return nil
	}
	return &senderHostAPI{HostID: hostID, SessionID: session, ProjectID: strings.TrimSpace(os.Getenv("AO_PROJECT_ID"))}
}

// cleanSenderName drops what would break a `[via <name>]` prefix, and cuts the name to its limit.
func cleanSenderName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == ']' || r == '#' || r == '\n' {
			return -1
		}
		return r
	}, name)
	if runes := []rune(name); len(runes) > 60 {
		name = string(runes[:60])
	}
	return name
}
