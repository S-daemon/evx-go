// Package app is the logic behind the evx desktop GUI: login state, the
// chat list, history, sending, and starting chats. It wraps the login and
// gateway packages; the Wails scaffold binds a thin wrapper around it.
package app

import (
	"encoding/base64"
	"fmt"
	"regexp"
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

// FileRef is one file attached to a message: an image, a document, or
// any other sandbox file. Path is a sandbox:// path or a /media/raw/ path;
// the bytes come from the gateway's media.raw download, never from the
// text, which only carries a placeholder for it.
type FileRef struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Mime    string `json:"mime,omitempty"`
	Label   string `json:"label,omitempty"`
	ByteLen int64  `json:"byte_len,omitempty"`
}

// CardRef is a small card the web app draws for a presentation event:
// a link, a finished space build, a browser task, and similar.
type CardRef struct {
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	URL      string `json:"url,omitempty"`
	Status   string `json:"status,omitempty"`
}

// HistoryEvent is one chat.history event, decoded for the UI.
type HistoryEvent struct {
	Seq       int64     `json:"seq"`
	Role      string    `json:"role"`
	MessageID string    `json:"message_id"`
	Text      string    `json:"text"`
	Options   []string  `json:"options,omitempty"`
	Files     []FileRef `json:"files,omitempty"`
	Card      *CardRef  `json:"card,omitempty"`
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

// isMainSession ports the reference's is_main: the server marks the
// main chat with is_primary, and older side chats carry is_thread false,
// so is_thread alone misclassifies them as main (their clicks then open
// the main chat's history). is_primary wins when present.
func isMainSession(s map[string]any) bool {
	if v, ok := s["is_primary"]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return !boolField(s, "is_thread")
}

func toSession(s map[string]any) SessionItem {
	main := isMainSession(s)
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
			if h, ok := toHistoryEvent(ev); ok {
				out = append(out, h)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Placeholders the web app swaps for UI: an inline widget, and a file
// the user attached. The app must strip them from the text and render
// the structured data instead, or an image message shows up as raw
// bytes and placeholders.
var (
	widgetRE = regexp.MustCompile(`[ \t]*\[\[?hatch_widget:[^\]\s]+\]\]?`)
	uploadRE = regexp.MustCompile(`[ \t]*\[(?:image|video|audio|file|document):[^\]\s]+ [^\]]+\]`)
	// Same placeholder shape with captures, to rebuild a FileRef when
	// the event carries no structured file rows (only the text).
	uploadParseRE = regexp.MustCompile(`\[(image|video|audio|file|document):([^\]\s]+) ([^\]]+)\]`)
	linkRE        = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
)

func toHistoryEvent(ev gateway.Event) (HistoryEvent, bool) {
	name, _ := ev["event_name"].(string)
	if name != "message.user" && name != "message.assistant" && name != "delta.presentation" {
		return HistoryEvent{}, false
	}
	p, _ := ev["payload"].(map[string]any)
	role, _ := p["role"].(string)
	if role == "" {
		role = strings.TrimPrefix(name, "message.")
	}
	text, _ := p["display_text"].(string)
	if text == "" {
		text, _ = p["content"].(string)
	}
	text = plainText(text)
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
	h := HistoryEvent{Seq: seq, Role: role, MessageID: mid}
	h.Files = eventFiles(p)
	h.Options = eventOptions(p)
	if name == "delta.presentation" {
		h.Card = eventCard(p)
	}
	// Fallback: when the event carries no structured file rows, the
	// [image:mime path] placeholders in the text are the only trace of
	// the attachment. Rebuild the file refs from them so the image can
	// still render instead of showing as raw placeholder text.
	if len(h.Files) == 0 {
		seen := map[string]bool{}
		for _, m := range uploadParseRE.FindAllStringSubmatch(text, -1) {
			path := strings.TrimSpace(m[3])
			if path == "" || seen[path] {
				continue
			}
			seen[path] = true
			kind := m[1]
			if kind == "document" {
				kind = "file"
			}
			h.Files = append(h.Files, FileRef{Path: path, Kind: kind, Mime: m[2]})
		}
	}
	// Placeholders are UI artifacts: strip them from the text whether
	// or not structured files were found, so they never render as text.
	text = widgetRE.ReplaceAllString(text, "")
	text = uploadRE.ReplaceAllString(text, "")
	h.Text = strings.TrimSpace(text)
	if h.Text == "" && len(h.Files) == 0 && len(h.Options) == 0 && h.Card == nil {
		return HistoryEvent{}, false
	}
	return h, true
}

// plainText strips the Unicode isolates the web app wraps display text in.
func plainText(s string) string {
	return strings.NewReplacer("\u2068", "", "\u2069", "").Replace(s)
}

// eventFiles lists the files attached to a message event: the
// metadata.attachments rows first, then the resource lists under
// payload.data (sandbox:// or /media/raw/ paths, variants.original).
func eventFiles(p map[string]any) []FileRef {
	var out []FileRef
	seen := map[string]bool{}
	add := func(path, kind, mime, label string, byteLen int64) {
		if path == "" || seen[path] {
			return
		}
		// Accept sandbox:// URLs, /media/raw/ paths, and bare
		// workspace/... paths (the form web-sent attachments arrive
		// with, e.g. workspace/user/media_library/image/screen.png).
		if !strings.HasPrefix(path, "sandbox://") && !strings.Contains(path, "/media/raw/") && !strings.HasPrefix(path, "workspace/") {
			return
		}
		seen[path] = true
		if kind == "" {
			kind = "file"
		}
		out = append(out, FileRef{Path: path, Kind: kind, Mime: mime, Label: label, ByteLen: byteLen})
	}
	if meta, _ := p["metadata"].(map[string]any); meta != nil {
		for _, a := range listOf(meta, "attachments") {
			am, _ := a.(map[string]any)
			if am == nil {
				continue
			}
			path, _ := am["path"].(string)
			mime, _ := am["mime_type"].(string)
			label, _ := am["filename"].(string)
			kind := strings.SplitN(mime, "/", 2)[0]
			if kind != "image" && kind != "video" && kind != "audio" {
				kind = "file"
			}
			add(path, kind, mime, label, intField(am, "bytes_len"))
		}
	}
	if data, _ := p["data"].(map[string]any); data != nil {
		for key, val := range data {
			items, ok := val.([]any)
			if !ok {
				continue
			}
			kind := strings.TrimSuffix(key, "s")
			if kind != "image" && kind != "video" && kind != "audio" {
				kind = "file"
			}
			for _, item := range items {
				im, _ := item.(map[string]any)
				if im == nil {
					continue
				}
				path, _ := im["path"].(string)
				if path == "" {
					if variants, _ := im["variants"].(map[string]any); variants != nil {
						path, _ = variants["original"].(string)
					}
				}
				if missing, _ := im["missing"].(bool); missing {
					continue
				}
				mime, _ := im["mime"].(string)
				label, _ := im["label"].(string)
				add(path, kind, mime, label, intField(im, "byte_len"))
			}
		}
	}
	return out
}

func listOf(m map[string]any, key string) []any {
	raw, _ := m[key].([]any)
	return raw
}

// eventOptions extracts quick-reply options from an assistant event.
// The structured form is payload.widgets with kind "option"; the older
// flat keys stay as a fallback.
func eventOptions(p map[string]any) []string {
	if raw, ok := p["widgets"].([]any); ok {
		for _, w := range raw {
			wm, _ := w.(map[string]any)
			if wm == nil || wm["kind"] != "option" {
				continue
			}
			data, _ := wm["data"].(map[string]any)
			var out []string
			for _, o := range listOf(data, "options") {
				if s, ok := o.(string); ok && s != "" {
					out = append(out, s)
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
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

// eventCard builds the small card for a presentation event, or nil.
func eventCard(p map[string]any) *CardRef {
	kind, _ := p["kind"].(string)
	data, _ := p["data"].(map[string]any)
	shown := plainText(strOf(p, "display_text"))
	link := linkRE.FindStringSubmatch(shown)
	if link == nil {
		link = linkRE.FindStringSubmatch(plainText(strOf(p, "fallback_text")))
	}
	title, subtitle, url, status := "", "", "", ""
	if link != nil {
		title, url = link[1], link[2]
	} else {
		title = shown
	}
	switch kind {
	case "external_link":
		if u := strOf(data, "url"); u != "" {
			url = u
		}
	case "internal_link_action_card":
		if t := plainText(strOf(data, "title")); t != "" {
			title = t
		}
		subtitle = plainText(strOf(data, "subtitle"))
		if inner, _ := data["data"].(map[string]any); inner != nil {
			if u := strOf(inner, "url"); u != "" {
				url = u
			}
		}
	case "space_build_completed":
		subtitle = plainText(strOf(data, "summary"))
		if title != "" && strings.HasPrefix(subtitle, title) {
			subtitle = strings.TrimLeft(subtitle[len(title):], " \u2014-\u2013:,.")
		}
	case "browser_task":
		site, _ := data["current_site"].(map[string]any)
		if strOf(data, "activity_title_source") == "state" {
			shown = plainText(strOf(site, "page_title"))
		}
		title = shown
		if title == "" {
			title = "Browser task"
		}
		subtitle = strOf(site, "domain")
		status = strOf(data, "display_state")
		if status == "" {
			status = strings.ToLower(strOf(data, "status"))
		}
	default:
		head, rest, _ := strings.Cut(shown, "\n")
		if strings.TrimSpace(head) != "" {
			title, subtitle = strings.TrimSpace(head), strings.TrimSpace(rest)
		}
	}
	if title == "" {
		return nil
	}
	return &CardRef{Kind: kind, Title: title, Subtitle: subtitle, URL: url, Status: status}
}

func strOf(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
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

// DownloadFile fetches a sandbox file's bytes through the tunnel and
// returns them base64-encoded for the frontend, which renders images
// inline and offers other files as downloads. A dead tunnel is re-dialed
// once, like any other read.
func (a *App) DownloadFile(path string) (string, error) {
	var data []byte
	err := a.withReconnect(func(gw *gateway.Gateway) error {
		b, err := gw.DownloadFile(path)
		if err != nil {
			return err
		}
		data = b
		return nil
	})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(data), nil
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

// Rename renames a side chat. A failed rename is the caller's problem;
// the chat itself already exists.
func (a *App) Rename(sessionID, title string) error {
	gw, err := a.gateway()
	if err != nil {
		return err
	}
	_, err = gw.CallJSON("session.rename", nil, map[string]any{
		"session_id": sessionID, "title": title,
	}, nil)
	return err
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
