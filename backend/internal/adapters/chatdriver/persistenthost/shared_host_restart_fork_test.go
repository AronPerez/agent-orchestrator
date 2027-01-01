//go:build !windows

package persistenthost

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

// A chat on a shared host asks for a computer restart as one with its own host
// does, and only when the restart is sure to help.
func TestAKilledSharedHostNeedsARestart(t *testing.T) {
	forBothProviders(t, func(t *testing.T, chats *sharedChats) {
		chats.killedHost()
		path := chats.readyRecord()
		var ready launchReady
		if err := readLaunchJSON(path, &ready); err != nil {
			t.Fatal(err)
		}
		ready.BootID = ""
		noBoot, err := json.Marshal(ready)
		if err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name   string
			record []byte
			want   bool
		}{
			{"killed since this computer started", nil, true},
			{"its record names no computer start", noBoot, false},
			{"its record cannot be read", []byte("{"), false},
		} {
			if tc.record != nil {
				if err := os.WriteFile(path, tc.record, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := chats.connect("old-a", 8*time.Second)
			if !errors.Is(err, ErrOwnershipInconclusive) || OnlyRestartRequired(err) != tc.want {
				t.Errorf("%s: open = %v, asks for a restart %v, want %v", tc.name, err, OnlyRestartRequired(err), tc.want)
			}
		}
	})
}
