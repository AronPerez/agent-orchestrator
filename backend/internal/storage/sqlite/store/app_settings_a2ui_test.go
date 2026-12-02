package store_test

import (
	"context"
	"testing"
	"time"
)

func TestA2UIChatSettingDefaultsOffAndRoundTrips(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	got, err := s.GetAppSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.A2UIChat {
		t.Fatal("the A2UI chat beta must be off by default")
	}
	for _, enabled := range []bool{true, false} {
		if err := s.SetA2UIChat(ctx, enabled, time.Unix(1_700_000_000, 0).UTC()); err != nil {
			t.Fatal(err)
		}
		if got, err = s.GetAppSettings(ctx); err != nil || got.A2UIChat != enabled {
			t.Fatalf("after set %v: %v (%v)", enabled, got.A2UIChat, err)
		}
	}
}
