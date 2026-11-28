package app

import (
	"testing"

	"github.com/S-daemon/evx/internal/gateway"
)

func TestToSessionMain(t *testing.T) {
	s := toSession(map[string]any{
		"session_id": "abc", "title": "", "is_thread": false,
		"pinned": false, "updated_at_ms": float64(1000),
	})
	if s.SessionID != nil {
		t.Fatal("main chat must have a nil session id")
	}
	if s.Title != "Main chat" {
		t.Fatalf("title = %q", s.Title)
	}
}

func TestToSessionThread(t *testing.T) {
	s := toSession(map[string]any{
		"session_id": "abc", "title": "Trip", "is_thread": true,
		"pinned": true, "updated_at_ms": float64(2000), "unread_count": float64(3),
	})
	if s.SessionID == nil || *s.SessionID != "abc" {
		t.Fatalf("session id = %v", s.SessionID)
	}
	if !s.Pinned || s.Unread != 3 {
		t.Fatalf("pinned=%v unread=%d", s.Pinned, s.Unread)
	}
}

func TestToHistoryEventRoles(t *testing.T) {
	ev := gateway.Event{
		"seq": float64(7), "event_name": "message.assistant",
		"payload": map[string]any{"display_text": "hi", "status": "done"},
	}
	h := toHistoryEvent(ev)
	if h.Role != "assistant" || h.Text != "hi" || h.Seq != 7 {
		t.Fatalf("got %+v", h)
	}
	ev2 := gateway.Event{
		"seq": float64(8), "event_name": "message.user",
		"payload": map[string]any{"role": "user", "content": "yo"},
	}
	if h := toHistoryEvent(ev2); h.Role != "user" || h.Text != "yo" {
		t.Fatalf("got %+v", h)
	}
}

func TestEventOptions(t *testing.T) {
	p := map[string]any{"quick_replies": []any{"Yes", "No"}}
	opts := eventOptions(p)
	if len(opts) != 2 || opts[0] != "Yes" {
		t.Fatalf("got %v", opts)
	}
	p2 := map[string]any{"options": []any{map[string]any{"text": "A"}, map[string]any{"label": "B"}}}
	opts = eventOptions(p2)
	if len(opts) != 2 || opts[1] != "B" {
		t.Fatalf("got %v", opts)
	}
	if got := eventOptions(map[string]any{}); got != nil {
		t.Fatalf("expected nil, got %v", got)
	}
}
