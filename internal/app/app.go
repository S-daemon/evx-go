// Package app is the logic behind the evx desktop GUI: login state, the
// chat list, history, sending, and starting chats. It wraps the login and
// gateway packages; the Wails scaffold binds a thin wrapper around it.
package app

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/S-daemon/evx/internal/gateway"
	"github.com/S-daemon/evx/internal/login"
)

// SessionItem is one chat in the sidebar.
type SessionItem struct {
	SessionID   *string `json:"session_id"`
	Title       string  `json:"title"`
	IsThread    bool    `json:"is_thread"`
	Pinned      bool    `json:"pinned"`
	Archived    bool    `json:"archived"`
	UpdatedAtMs int64   `json:"updated_at_ms"`
	Unread      int64   `json:"unread"`
}

// HistoryEvent is one chat.history event, decoded for the UI.
type HistoryEvent struct {
	Seq       int64    `json:"seq"`
	Role      string   `json:"role"`
	MessageID string   `json:"message_id"`
	Text      string   `json:"text"`
	Options   []string `json:"options,omitempty"`
}

// App holds the logged-in session and the gateway connection.
type App struct {
	mu     sync.Mutex
	sess   *login.LoginSession
	gw     *gateway.Gateway
	wsURL  string // override for tests: a fake gateway
	cookie string // cookie file used for the last login
}

// New returns an App. wsURL overrides the tunnel URL (tests only).
func New(wsURL string) *App {
	return &App{wsURL: wsURL}
}

// Login logs in from a cookies.txt file and connects the tunnel.
func (a *App) Login(cookieFile string) (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sess, err := login.LoginFromFile(cookieFile, "")
	if err != nil {
		return nil, err
	}
	if err := a.connectLocked(sess); err != nil {
		return nil, err
	}
	a.cookie = cookieFile
	return map[string]any{"ok": true, "vm_id": sess.VMID}, nil
}

// Status reports whether a saved login still works, connecting if needed.
func (a *App) Status() (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gw != nil && a.sess != nil {
		return map[string]any{"ok": true, "vm_id": a.sess.VMID}, nil
	}
	sess, _, _, err := login.LoginFromCookieFiles("")
	if err != nil {
		return nil, err
	}
	if err := a.connectLocked(sess); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "vm_id": sess.VMID}, nil
}

func (a *App) connectLocked(sess *login.LoginSession) error {
	if a.gw != nil {
		a.gw.Close()
		a.gw = nil
	}
	gw, err := gateway.New(sess.VMID, sess.HatchToken, a.wsURL)
	if err != nil {
		return err
	}
	a.sess, a.gw = sess, gw
	return nil
}

func (a *App) gateway() (*gateway.Gateway, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gw == nil {
		return nil, fmt.Errorf("not logged in")
	}
	return a.gw, nil
}

// withReconnect runs fn against the tunnel; if it fails, the tunnel is
// re-dialed once and fn runs again. A long-lived WebSocket dies silently
// on a home network (firewall, antivirus, VPN, idle NAT kill), so a
// single failure must not brick the app until restart. Only idempotent
// reads and send-only go through here; NewChat does not retry, because
// re-running session.start would open a second chat.
func (a *App) withReconnect(fn func(gw *gateway.Gateway) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gw == nil {
		return fmt.Errorf("not logged in")
	}
	if err := fn(a.gw); err == nil {
		return nil
	}
	if err := a.gw.Reconnect(); err != nil {
		return err
	}
	return fn(a.gw)
}

// ListSessions returns the chats: main first, then pinned, then newest.
func (a *App) ListSessions() ([]SessionItem, error) {
	var items []SessionItem
	err := a.withReconnect(func(gw *gateway.Gateway) error {
		res, err := gw.Sessions()
		if err != nil {
			return err
		}
		m, _ := res.(map[string]any)
		raw, _ := m["sessions"].([]any)
		items = make([]SessionItem, 0, len(raw))
		for _, s := range raw {
			sm, ok := s.(map[string]any)
			if !ok || boolField(sm, "archived") {
				continue
			}
			items = append(items, toSession(sm))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Safety net: the main chat must always be there, even if the server
	// ever omits it from the list.
	hasMain := false
	for _, it := range items {
		if it.SessionID == nil {
			hasMain = true
			break
		}
	}
	if !hasMain {
		items = append([]SessionItem{{
			SessionID: nil, Title: "Main chat",
		}}, items...)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if (items[i].SessionID == nil) != (items[j].SessionID == nil) {
			return items[i].SessionID == nil
		}
		if items[i].Pinned != items[j].Pinned {
			return items[i].Pinned
		}
		return items[i].UpdatedAtMs > items[j].UpdatedAtMs
	})
	return items, nil
}

func toSession(s map[string]any) SessionItem {
	main := !boolField(s, "is_thread")
	var id *string
	if !main {
		if v, _ := s["session_id"].(string); v != "" {
			id = &v
		}
	}
	title, _ := s["title"].(string)
	if title == "" {
		if main {
			title = "Main chat"
		} else {
			title = "untitled"
		}
	}
	return SessionItem{
		SessionID:   id,
		Title:       title,
		IsThread:    boolField(s, "is_thread"),
		Pinned:      boolField(s, "pinned"),
		Archived:    boolField(s, "archived"),
		UpdatedAtMs: intField(s, "updated_at_ms"),
		Unread:      intField(s, "unread_count"),
	}
}

// GetHistory returns the newest history events for a chat, oldest first.
// sessionID "" means the main chat.
func (a *App) GetHistory(sessionID string, limit int) ([]HistoryEvent, error) {
	var out []HistoryEvent
	err := a.withReconnect(func(gw *gateway.Gateway) error {
		evs, err := gw.ChatHistory(limit, sessionID)
		if err != nil {
			return err
		}
		out = make([]HistoryEvent, 0, len(evs))
		for _, ev := range evs {
			out = append(out, toHistoryEvent(ev))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func toHistoryEvent(ev gateway.Event) HistoryEvent {
	p, _ := ev["payload"].(map[string]any)
	role, _ := p["role"].(string)
	if role == "" {
		if name, _ := ev["event_name"].(string); name != "" {
			role = strings.TrimPrefix(name, "message.")
		}
	}
	text, _ := p["display_text"].(string)
	if text == "" {
		text, _ = p["content"].(string)
	}
	mid, _ := p["message_id"].(string)
	if mid == "" {
		mid, _ = ev["message_id"].(string)
	}
	var seq int64
	switch v := ev["seq"].(type) {
	case float64:
		seq = int64(v)
	case int64:
		seq = v
	}
	return HistoryEvent{
		Seq: seq, Role: role, MessageID: mid, Text: text,
		Options: eventOptions(p),
	}
}

// eventOptions extracts quick-reply options from an assistant event.
func eventOptions(p map[string]any) []string {
	for _, key := range []string{"options", "quick_replies", "suggested_replies"} {
		raw, ok := p[key].([]any)
		if !ok {
			continue
		}
		var out []string
		for _, v := range raw {
			switch t := v.(type) {
			case string:
				out = append(out, t)
			case map[string]any:
				if s, _ := t["text"].(string); s != "" {
					out = append(out, s)
				} else if s, _ := t["label"].(string); s != "" {
					out = append(out, s)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// Send opens chat.stream and returns at once. The reply arrives through
// the history poll (GetHistory), like the Python app's send_only.
// A dead tunnel is re-dialed once and the send retried: a failed write
// means the frame never left, so retrying cannot double-send.
func (a *App) Send(text, sessionID string) error {
	return a.withReconnect(func(gw *gateway.Gateway) error {
		return gw.SendOnly(text, sessionID)
	})
}

// NewChat starts a side chat and returns its session id. The server
// ignores a title on start, so the chat is renamed afterwards.
func (a *App) NewChat(title string) (string, error) {
	gw, err := a.gateway()
	if err != nil {
		return "", err
	}
	res, err := gw.CallJSON("session.start", nil, map[string]any{
		"method": "/api/session/start",
		"params": map[string]any{"origin": "fresh", "lifecycle": "persistent"},
	}, nil)
	if err != nil {
		return "", err
	}
	m, _ := res.(map[string]any)
	sid, _ := m["session_id"].(string)
	if sid == "" {
		sid, _ = m["id"].(string)
	}
	if sid == "" {
		return "", fmt.Errorf("session.start returned no session id")
	}
	if title != "" {
		// A failed rename must not hide the new chat's id.
		_, _ = gw.CallJSON("session.rename", nil, map[string]any{
			"session_id": sid, "title": title,
		}, nil)
	}
	return sid, nil
}

// Close closes the tunnel.
func (a *App) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gw != nil {
		a.gw.Close()
		a.gw = nil
	}
}

func boolField(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

func intField(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	}
	return 0
}
