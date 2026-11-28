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

// A side chat the server marks is_thread false but is_primary false is
// still a thread: the app must keep its session id, or opening it shows
// the main chat instead (live bug, v0.2.5).
func TestToSessionPrimaryFalseKeepsID(t *testing.T) {
	s := toSession(map[string]any{
		"session_id": "abc", "title": "Trip", "is_thread": false,
		"is_primary": false, "updated_at_ms": float64(2000),
	})
	if s.SessionID == nil || *s.SessionID != "abc" {
		t.Fatalf("session id = %v", s.SessionID)
	}
}

func TestToSessionPrimaryTrueIsMain(t *testing.T) {
	s := toSession(map[string]any{
		"session_id": "abc", "title": "", "is_thread": true,
		"is_primary": true, "updated_at_ms": float64(1000),
	})
	if s.SessionID != nil {
		t.Fatal("is_primary true must have a nil session id")
	}
}

func TestToHistoryEventRoles(t *testing.T) {
	ev := gateway.Event{
		"seq": float64(7), "event_name": "message.assistant",
		"payload": map[string]any{"display_text": "hi", "status": "done"},
	}
	h, ok := toHistoryEvent(ev)
	if !ok || h.Role != "assistant" || h.Text != "hi" || h.Seq != 7 {
		t.Fatalf("got %+v ok=%v", h, ok)
	}
	ev2 := gateway.Event{
		"seq": float64(8), "event_name": "message.user",
		"payload": map[string]any{"role": "user", "content": "yo"},
	}
	if h, ok := toHistoryEvent(ev2); !ok || h.Role != "user" || h.Text != "yo" {
		t.Fatalf("got %+v ok=%v", h, ok)
	}
}

func TestToHistoryEventImage(t *testing.T) {
	ev := gateway.Event{
		"seq": float64(9), "event_name": "message.user",
		"payload": map[string]any{
			"role":         "user",
			"display_text": "look [image:abc123 screenshot.png]",
			"metadata": map[string]any{"attachments": []any{map[string]any{
				"path": "sandbox://workspace/screen.png", "mime_type": "image/png",
				"filename": "screen.png", "bytes_len": float64(42000),
			}}},
		},
	}
	h, ok := toHistoryEvent(ev)
	if !ok {
		t.Fatal("image event must not be skipped")
	}
	if h.Text != "look" {
		t.Fatalf("placeholder not stripped: %q", h.Text)
	}
	if len(h.Files) != 1 || h.Files[0].Kind != "image" || h.Files[0].Path != "sandbox://workspace/screen.png" {
		t.Fatalf("files = %+v", h.Files)
	}
}

// Regression: a web-sent image whose attachment path is a bare
// workspace/... path (no sandbox:// prefix) must still render, and the
// placeholder must be stripped from the text.
func TestToHistoryEventBareWorkspacePath(t *testing.T) {
	ev := gateway.Event{
		"seq": float64(10), "event_name": "message.user",
		"payload": map[string]any{
			"role":         "user",
			"display_text": "[image:image/png workspace/user/media_library/image/screen.png]\narchivo de prueba. prueba 1. imagen con texto.",
			"metadata": map[string]any{"attachments": []any{map[string]any{
				"path": "workspace/user/media_library/image/screen.png", "mime_type": "image/png",
				"filename": "screen.png", "bytes_len": float64(42000),
			}}},
		},
	}
	h, ok := toHistoryEvent(ev)
	if !ok {
		t.Fatal("image event must not be skipped")
	}
	if h.Text != "archivo de prueba. prueba 1. imagen con texto." {
		t.Fatalf("placeholder not stripped: %q", h.Text)
	}
	if len(h.Files) != 1 || h.Files[0].Kind != "image" || h.Files[0].Path != "workspace/user/media_library/image/screen.png" {
		t.Fatalf("files = %+v", h.Files)
	}
}

// Regression: when the event carries no structured file rows at all,
// the [image:mime path] placeholder in the text is the only trace of
// the attachment — rebuild the file ref from it.
func TestToHistoryEventPlaceholderOnly(t *testing.T) {
	ev := gateway.Event{
		"seq": float64(11), "event_name": "message.user",
		"payload": map[string]any{
			"role":         "user",
			"display_text": "[image:image/png workspace/user/media_library/image/screen.png]\narchivo de prueba. prueba 1. imagen con texto.",
		},
	}
	h, ok := toHistoryEvent(ev)
	if !ok {
		t.Fatal("image event must not be skipped")
	}
	if h.Text != "archivo de prueba. prueba 1. imagen con texto." {
		t.Fatalf("placeholder not stripped: %q", h.Text)
	}
	if len(h.Files) != 1 || h.Files[0].Kind != "image" || h.Files[0].Mime != "image/png" || h.Files[0].Path != "workspace/user/media_library/image/screen.png" {
		t.Fatalf("files = %+v", h.Files)
	}
}

func TestToHistoryEventWidgetOptions(t *testing.T) {
	ev := gateway.Event{
		"seq": float64(10), "event_name": "message.assistant",
		"payload": map[string]any{
			"role":         "assistant",
			"display_text": "pick one [[hatch_widget:widget-1]]",
			"widgets": []any{map[string]any{
				"kind": "option", "widget_id": "widget-1",
				"data": map[string]any{"options": []any{"Yes", "No"}},
			}},
		},
	}
	h, ok := toHistoryEvent(ev)
	if !ok || h.Text != "pick one" || len(h.Options) != 2 || h.Options[0] != "Yes" {
		t.Fatalf("got %+v ok=%v", h, ok)
	}
}

func TestToHistoryEventPresentation(t *testing.T) {
	ev := gateway.Event{
		"seq": float64(11), "event_name": "delta.presentation",
		"payload": map[string]any{
			"role": "assistant", "kind": "external_link",
			"display_text": "[Build #13](https://github.com/x/y/actions/runs/1)",
			"data":         map[string]any{"url": "https://github.com/x/y/actions/runs/1"},
		},
	}
	h, ok := toHistoryEvent(ev)
	if !ok || h.Card == nil || h.Card.Title != "Build #13" || h.Card.URL == "" {
		t.Fatalf("got %+v ok=%v", h, ok)
	}
}

func TestToHistoryEventSkipped(t *testing.T) {
	// An event with no text, files, options or card carries nothing to show.
	ev := gateway.Event{
		"seq": float64(12), "event_name": "message.assistant",
		"payload": map[string]any{"role": "assistant", "display_text": ""},
	}
	if _, ok := toHistoryEvent(ev); ok {
		t.Fatal("empty event must be skipped")
	}
	// Unknown event kinds never reach the message list.
	ev2 := gateway.Event{
		"seq": float64(13), "event_name": "delta.status",
		"payload": map[string]any{"display_text": "working"},
	}
	if _, ok := toHistoryEvent(ev2); ok {
		t.Fatal("status event must be skipped")
	}
}

func TestEventFilesDataResources(t *testing.T) {
	p := map[string]any{"data": map[string]any{"images": []any{map[string]any{
		"path": "sandbox://workspace/a.png", "mime": "image/png",
		"label": "a.png", "byte_len": float64(100),
	}, map[string]any{
		"variants": map[string]any{"original": "/media/raw/workspace/b.png"},
		"mime":     "image/png",
	}}}}
	files := eventFiles(p)
	if len(files) != 2 || files[1].Path != "/media/raw/workspace/b.png" {
		t.Fatalf("files = %+v", files)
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
