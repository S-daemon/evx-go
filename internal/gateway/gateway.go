// Package gateway talks to the user's personal VM gateway the way the
// muse.ai web app does: a WebSocket to wss://hatch.metaaivm.com/v1/noise,
// a Noise_XX handshake with empty payloads, then protobuf envelopes
// carrying JSON requests.
//
// Takes a logged-in session (vm_id + hatch token) from the login package.
// Never prints, logs, or commits cookies or tokens. Exactly one consumer
// of the WebSocket at a time: concurrent reads corrupt the stateful Noise
// decrypt.
package gateway

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/flynn/noise"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/S-daemon/evx/internal/config"
)

// UA is the Chrome user agent the web app sends.
const UA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/153.0.0.0 Safari/537.36"

// GatewayHost is the hatch tunnel host.
const GatewayHost = "hatch.metaaivm.com"

// DefaultTimeout bounds a single request/response exchange.
const DefaultTimeout = 30 * time.Second

// GatewayError is a non-2xx status from the gateway.
type GatewayError struct {
	Status  int
	Payload string
}

func (e *GatewayError) Error() string {
	return fmt.Sprintf("gateway status=%d payload=%q", e.Status, e.Payload)
}

// TimeoutError is a gateway call that did not finish in time.
type TimeoutError struct {
	Method string
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("gateway %s timed out", e.Method)
}

// Event is one chat.history event, decoded from JSON.
type Event map[string]any

// Reply is one genuine assistant reply.
type Reply struct {
	Seq  int64
	Text string
}

// Gateway is one authenticated connection to the personal VM gateway.
type Gateway struct {
	vmID       string
	hatchToken string
	wsURL      string
	conn       *websocket.Conn
	sendCS     *noise.CipherState
	recvCS     *noise.CipherState
	stream     int64
	sendMu     sync.Mutex
	recvMu     sync.Mutex
	chunks     map[int64]map[uint32][]byte
}

// WSURL builds the tunnel URL for a VM.
func WSURL(vmID, hatchToken string) string {
	return "wss://" + GatewayHost + "/v1/noise?vm_id=" + url.QueryEscape(vmID) +
		"&auth_token=" + url.QueryEscape(hatchToken)
}

// New dials the tunnel and runs the Noise_XX handshake (3 messages with
// empty payloads). wsURL overrides the tunnel URL (tests: a fake server).
// The dial is retried a few times: the edge answers 502 while the gateway
// is briefly unreachable, and one failed handshake should not end the
// login. Each attempt is independent (fresh keypair, fresh handshake).
func New(vmID, hatchToken, wsURL string) (*Gateway, error) {
	if wsURL == "" {
		wsURL = WSURL(vmID, hatchToken)
	}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		var g *Gateway
		g, err = newOnce(vmID, hatchToken, wsURL)
		if err == nil {
			return g, nil
		}
		if attempt < 2 {
			time.Sleep(2 * time.Second)
		}
	}
	return nil, err
}

func newOnce(vmID, hatchToken, wsURL string) (*Gateway, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	header := http.Header{}
	header.Set("User-Agent", UA)
	header.Set("Origin", "https://muse.ai")
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return nil, fmt.Errorf("gateway dial: %w", err)
	}
	g := &Gateway{vmID: vmID, hatchToken: hatchToken, wsURL: wsURL, conn: conn, chunks: map[int64]map[uint32][]byte{}}
	if err := g.handshake(ctx); err != nil {
		conn.Close(websocket.StatusInternalError, "handshake failed")
		return nil, err
	}
	return g, nil
}

// Reconnect drops the current tunnel and dials a fresh one (new Noise
// handshake, stream ids restart). The desktop app holds one long-lived
// WebSocket, and a home NAT, firewall, antivirus or VPN can silently
// kill it while idle; without a re-dial every later call fails until
// the app restarts. The re-dial is retried a few times, like New: the
// edge answers 502 while the gateway is briefly unreachable, and one
// failed re-dial must not end the session.
func (g *Gateway) Reconnect() error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = g.reconnectOnce(); err == nil {
			return nil
		}
		if attempt < 2 {
			time.Sleep(2 * time.Second)
		}
	}
	return err
}

func (g *Gateway) reconnectOnce() error {
	if g.conn != nil {
		_ = g.conn.Close(websocket.StatusNormalClosure, "reconnect")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	header := http.Header{}
	header.Set("User-Agent", UA)
	header.Set("Origin", "https://muse.ai")
	conn, _, err := websocket.Dial(ctx, g.wsURL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return fmt.Errorf("gateway re-dial: %w", err)
	}
	g.conn = conn
	g.stream = 0
	g.chunks = map[int64]map[uint32][]byte{}
	if err := g.handshake(ctx); err != nil {
		conn.Close(websocket.StatusInternalError, "handshake failed")
		return err
	}
	return nil
}

func (g *Gateway) handshake(ctx context.Context) error {
	keypair, err := noise.DH25519.GenerateKeypair(rand.Reader)
	if err != nil {
		return err
	}
	cs := noise.NewCipherSuite(noise.DH25519, noise.CipherAESGCM, noise.HashSHA256)
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:   cs,
		Random:        rand.Reader,
		Pattern:       noise.HandshakeXX,
		Initiator:     true,
		StaticKeypair: keypair,
	})
	if err != nil {
		return err
	}
	write := func() ([]byte, *noise.CipherState, *noise.CipherState, error) {
		msg, send, recv, err := hs.WriteMessage(nil, nil)
		if err != nil {
			return nil, nil, nil, err
		}
		wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := g.conn.Write(wctx, websocket.MessageBinary, msg); err != nil {
			return nil, nil, nil, err
		}
		return msg, send, recv, nil
	}
	read := func() error {
		rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		_, data, err := g.conn.Read(rctx)
		if err != nil {
			return err
		}
		if _, _, _, err := hs.ReadMessage(nil, data); err != nil {
			return err
		}
		return nil
	}
	if _, _, _, err := write(); err != nil {
		return fmt.Errorf("handshake message 1: %w", err)
	}
	if err := read(); err != nil {
		return fmt.Errorf("handshake message 2: %w", err)
	}
	// Message 3 completes the handshake: the returned states encrypt
	// messages to the peer and decrypt messages from the peer.
	if _, send, recv, err := write(); err != nil {
		return fmt.Errorf("handshake message 3: %w", err)
	} else {
		g.sendCS, g.recvCS = send, recv
	}
	return nil
}

// -- low-level framing -----------------------------------------------------

// sendEnvelope encrypts one NoiseTransportFrame carrying a ServiceRequest.
func (g *Gateway) sendEnvelope(service int32, frameBytes []byte) error {
	outer := newMessage("hatch.noise.ServiceRequest")
	setEnum(outer, "service", service)
	setBytes(outer, "payload", frameBytes)
	outerBytes, err := proto.Marshal(outer)
	if err != nil {
		return err
	}
	var chunkID int64
	if n, err := rand.Int(rand.Reader, big.NewInt(1<<62)); err == nil {
		chunkID = n.Int64()
	}
	fr := newMessage("ingress_rev_proxy.NoiseTransportFrame")
	setInt(fr, "chunk_id", chunkID)
	setUint(fr, "chunk_index", 0)
	setUint(fr, "total_chunks", 1)
	setBytes(fr, "payload", outerBytes)
	frBytes, err := proto.Marshal(fr)
	if err != nil {
		return err
	}
	ct, err := g.sendCS.Encrypt(nil, nil, frBytes)
	if err != nil {
		return err
	}
	g.sendMu.Lock()
	defer g.sendMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return g.conn.Write(ctx, websocket.MessageBinary, ct)
}

// readFrame returns the next ServiceFrame, joining multi-chunk transport
// frames. deadline bounds the whole read.
func (g *Gateway) readFrame(deadline time.Time) (*dynamicpb.Message, error) {
	g.recvMu.Lock()
	defer g.recvMu.Unlock()
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, &TimeoutError{Method: "gateway response"}
		}
		ctx, cancel := context.WithTimeout(context.Background(), remaining)
		_, data, err := g.conn.Read(ctx)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, &TimeoutError{Method: "gateway response"}
			}
			return nil, err
		}
		pt, err := g.recvCS.Decrypt(nil, nil, data)
		if err != nil {
			return nil, fmt.Errorf("noise decrypt: %w", err)
		}
		ntf := newMessage("ingress_rev_proxy.NoiseTransportFrame")
		if err := proto.Unmarshal(pt, ntf); err != nil {
			return nil, fmt.Errorf("bad transport frame: %w", err)
		}
		payload := getBytes(ntf, "payload")
		total := getUint(ntf, "total_chunks")
		if total > 1 {
			id := getInt(ntf, "chunk_id")
			parts := g.chunks[id]
			if parts == nil {
				parts = map[uint32][]byte{}
				g.chunks[id] = parts
			}
			parts[getUint(ntf, "chunk_index")] = payload
			complete := true
			for i := uint32(0); i < uint32(total); i++ {
				if _, ok := parts[i]; !ok {
					complete = false
					break
				}
			}
			if !complete {
				continue
			}
			delete(g.chunks, id)
			var joined []byte
			for i := uint32(0); i < uint32(total); i++ {
				joined = append(joined, parts[i]...)
			}
			payload = joined
		}
		sr := newMessage("hatch.noise.ServiceResponse")
		if err := proto.Unmarshal(payload, sr); err != nil {
			return nil, fmt.Errorf("bad service response: %w", err)
		}
		sf := newMessage("hatch.noise.ServiceFrame")
		if err := proto.Unmarshal(getBytes(sr, "payload"), sf); err != nil {
			return nil, fmt.Errorf("bad service frame: %w", err)
		}
		return sf, nil
	}
}

// open sends one ApplicationRequest and returns its stream id.
func (g *Gateway) open(method string, pathParams map[string]string, body any, query map[string]string, route Route) (int64, error) {
	path := route.Path
	for k, v := range pathParams {
		path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(v))
	}
	if len(query) > 0 {
		q := url.Values{}
		for k, v := range query {
			if v != "" {
				q.Set(k, v)
			}
		}
		if enc := q.Encode(); enc != "" {
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			path += sep + enc
		}
	}
	if route.RequestBody == "empty" {
		body = nil
	}
	var raw []byte
	if body != nil {
		switch b := body.(type) {
		case []byte:
			raw = b
		default:
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				return 0, err
			}
		}
	}
	req := newMessage("hatch.noise.ApplicationRequest")
	setString(req, "verb", route.HTTP)
	setString(req, "path", path)
	if raw != nil {
		h1 := newMessage("hatch.noise.Header")
		setString(h1, "key", "x-request-id")
		setString(h1, "value", newUUID())
		h2 := newMessage("hatch.noise.Header")
		setString(h2, "key", "content-type")
		setString(h2, "value", "application/json")
		appendMessages(req, "headers", h1, h2)
	}
	setBytes(req, "body", raw)
	setBool(req, "end_body", true)
	frame := newMessage("hatch.noise.ServiceFrame")
	setInt(frame, "stream_id", g.stream)
	setMessage(frame, "request", req)
	sid := g.stream
	g.stream++
	frameBytes, err := proto.Marshal(frame)
	if err != nil {
		return 0, err
	}
	service := ServiceIDs["daemon"]
	if route.Service != "" {
		if id, ok := ServiceIDs[route.Service]; ok {
			service = id
		}
	}
	if err := g.sendEnvelope(service, frameBytes); err != nil {
		return 0, err
	}
	return sid, nil
}

// exchange sends one request and feeds 2xx body bytes to sink.
// timeout <= 0 uses the route's own requestTimeoutMs.
func (g *Gateway) exchange(method string, pathParams map[string]string, body any, query map[string]string, timeout time.Duration, route Route, sink func([]byte)) (map[string]string, error) {
	if timeout <= 0 {
		if route.RequestTimeoutMs > 0 {
			timeout = time.Duration(route.RequestTimeoutMs) * time.Millisecond
		} else {
			timeout = DefaultTimeout
		}
	}
	// GET requests carry their parameters in the query string, never in a
	// body (the Python client converts any dict body to query params).
	if route.HTTP == "GET" && body != nil && query == nil {
		if m, ok := body.(map[string]any); ok {
			query = map[string]string{}
			for k, v := range m {
				query[k] = fmt.Sprint(v)
			}
			body = nil
		}
	}
	sid, err := g.open(method, pathParams, body, query, route)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	var status *int
	headers := map[string]string{}
	var errBody []byte
	done := false
	for time.Now().Before(deadline) && !done {
		sf, err := g.readFrame(deadline)
		if err != nil {
			return nil, err
		}
		frame := sf
		if getInt(frame, "stream_id") != sid {
			continue
		}
		switch whichOneof(frame, "kind") {
		case "response":
			resp := getMessage(frame, "response")
			st := int(getInt(resp, "status"))
			status = &st
			for _, h := range repeatedMessages(resp, "headers") {
				headers[strings.ToLower(getString(h, "key"))] = getString(h, "value")
			}
			if b := getBytes(resp, "body"); len(b) > 0 {
				if st >= 200 && st < 300 {
					sink(b)
				} else {
					errBody = append(errBody, b...)
				}
			}
			done = getBool(resp, "end_body")
		case "body_chunk":
			chunk := getMessage(frame, "body_chunk")
			if status != nil {
				if *status >= 200 && *status < 300 {
					sink(getBytes(chunk, "data"))
				} else {
					errBody = append(errBody, getBytes(chunk, "data")...)
				}
			}
			done = getBool(chunk, "end_body")
		case "reset":
			reset := getMessage(frame, "reset")
			return nil, &GatewayError{Status: -1, Payload: fmt.Sprintf("stream reset %d: %s", getInt(reset, "code"), getString(reset, "reason"))}
		}
	}
	if status == nil {
		return nil, &TimeoutError{Method: method}
	}
	if *status < 200 || *status >= 300 {
		return nil, &GatewayError{Status: *status, Payload: string(truncate(errBody, 500))}
	}
	if !done {
		return nil, &TimeoutError{Method: method}
	}
	return headers, nil
}

// Request sends one unary request and returns the joined body bytes.
func (g *Gateway) Request(method string, pathParams map[string]string, body any, query map[string]string, timeout time.Duration) ([]byte, error) {
	route, ok := Routes[method]
	if !ok {
		return nil, fmt.Errorf("unknown route %s", method)
	}
	var chunks []byte
	_, err := g.exchange(method, pathParams, body, query, timeout, route, func(b []byte) {
		chunks = append(chunks, b...)
	})
	return chunks, err
}

// CallJSON sends one request and decodes the JSON result.
func (g *Gateway) CallJSON(method string, pathParams map[string]string, body any, query map[string]string) (any, error) {
	raw, err := g.Request(method, pathParams, body, query, DefaultTimeout)
	if err != nil {
		return nil, err
	}
	var d any
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, &GatewayError{Status: -1, Payload: fmt.Sprintf("non-JSON response: %.200q", raw)}
	}
	if m, ok := d.(map[string]any); ok {
		if okVal, isBool := m["ok"].(bool); isBool && !okVal {
			return nil, &GatewayError{Status: -1, Payload: fmt.Sprintf("api error: %v", m["error"])}
		}
		if result, has := m["result"]; has {
			return result, nil
		}
	}
	return d, nil
}

// -- chat: history + send --------------------------------------------------

// ChatHistory returns the newest history events, sorted by seq.
func (g *Gateway) ChatHistory(limit int, sessionID string) ([]Event, error) {
	body := map[string]any{"limit": limit}
	if sessionID != "" {
		body["session_id"] = sessionID
	}
	res, err := g.CallJSON("chat.history", nil, body, nil)
	if err != nil {
		return nil, err
	}
	m, _ := res.(map[string]any)
	raw, _ := m["chat_events"].([]any)
	events := make([]Event, 0, len(raw))
	for _, e := range raw {
		if em, ok := e.(map[string]any); ok {
			events = append(events, em)
		}
	}
	sort.Slice(events, func(i, j int) bool { return seqOf(events[i]) < seqOf(events[j]) })
	return events, nil
}

// LastSeq is the newest seq in the chat, or 0.
func (g *Gateway) LastSeq(sessionID string) (int64, error) {
	evs, err := g.ChatHistory(1, sessionID)
	if err != nil {
		return 0, err
	}
	if len(evs) == 0 {
		return 0, nil
	}
	return seqOf(evs[len(evs)-1]), nil
}

// FmtEvent extracts (seq, role, message_id, text) from a history event.
func FmtEvent(e Event) Reply {
	p, _ := e["payload"].(map[string]any)
	role, _ := p["role"].(string)
	if role == "" {
		role, _ = e["event_name"].(string)
	}
	text, _ := p["display_text"].(string)
	if text == "" {
		text, _ = p["content"].(string)
	}
	mid, _ := p["message_id"].(string)
	if mid == "" {
		mid, _ = e["message_id"].(string)
	}
	return Reply{Seq: seqOf(e), Text: text}
}

// NewReplies returns genuine assistant replies newer than after.
// A reply is a message.assistant event with a status, non-empty text,
// and an empty reply_to_message_id. Events with a reply_to_message_id
// are background pushes, not replies.
func (g *Gateway) NewReplies(after int64, sessionID string) ([]Reply, error) {
	evs, err := g.ChatHistory(15, sessionID)
	if err != nil {
		return nil, err
	}
	var found []Reply
	for _, ev := range evs {
		p, _ := ev["payload"].(map[string]any)
		if hasReplyTo(ev, p) {
			continue
		}
		if ev["event_name"] != "message.assistant" || seqOf(ev) <= after {
			continue
		}
		status, _ := p["status"].(string)
		r := FmtEvent(ev)
		if status == "" || r.Text == "" {
			continue
		}
		found = append(found, r)
	}
	return found, nil
}

func hasReplyTo(ev Event, p map[string]any) bool {
	if v, _ := ev["reply_to_message_id"].(string); v != "" {
		return true
	}
	if v, _ := p["reply_to_message_id"].(string); v != "" {
		return true
	}
	return false
}

// SendOnly opens chat.stream with the message and returns immediately.
// The reply arrives in chat.history; poll for it with NewReplies or
// ChatHistory.
func (g *Gateway) SendOnly(text, sessionID string) error {
	body := map[string]any{
		"items":        []any{map[string]any{"type": "text", "text": text}},
		"node_id":      config.NodeID(),
		"capabilities": map[string]any{},
	}
	if sessionID != "" {
		body["session_id"] = sessionID
	}
	route := Routes["chat.stream"]
	_, err := g.open("chat.stream", nil, body, nil, route)
	return err
}

// SendMessage sends one chat message and returns the assistant replies.
//
// It opens chat.stream, then polls chat.history for replies newer than
// the baseline seq read before sending. If the baseline read fails,
// nothing is sent: a baseline of 0 would return an old reply as the new
// answer. onReply is called with each reply the moment it arrives.
func (g *Gateway) SendMessage(text, sessionID string, wait, poll, quiet time.Duration, onReply func(Reply)) ([]Reply, error) {
	seen, err := g.LastSeq(sessionID)
	if err != nil {
		return nil, err
	}
	if err := g.SendOnly(text, sessionID); err != nil {
		return nil, err
	}
	var replies []Reply
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		time.Sleep(poll)
		evs, err := g.NewReplies(seen, sessionID)
		if err != nil {
			var gwErr *GatewayError
			var toErr *TimeoutError
			if errors.As(err, &gwErr) || errors.As(err, &toErr) {
				continue
			}
			return nil, err
		}
		for _, r := range evs {
			replies = append(replies, r)
			seen = r.Seq
			if onReply != nil {
				onReply(r)
			}
		}
		if len(evs) > 0 {
			// Keep listening briefly: the agent often sends follow-ups.
			deadline = time.Now().Add(quiet)
		}
	}
	return replies, nil
}

// Sessions lists the user's chats (raw sessions.list result).
func (g *Gateway) Sessions() (any, error) {
	return g.CallJSON("sessions.list", nil, nil, nil)
}

// DownloadFile returns the bytes of a file in the agent's sandbox. The
// web app loads these from GET /media/raw/<path> on the VM; here the same
// request rides the Noise tunnel (plain TLS to the per-VM host is reset
// at the edge). There is no media.raw route in routes.json — the web app
// builds it ad-hoc per file, so this method builds its route the same
// way instead of looking one up.
func (g *Gateway) DownloadFile(ref string) ([]byte, error) {
	path, err := mediaPath(ref)
	if err != nil {
		return nil, err
	}
	route := Route{Method: "media.raw", HTTP: "GET", Path: path}
	var out []byte
	_, err = g.exchange("media.raw", nil, nil, nil, 300*time.Second, route, func(b []byte) {
		out = append(out, b...)
	})
	return out, err
}

// mediaPath maps a sandbox path, media URL, or resource dict to a
// /media/raw/... path, the way the web app addresses sandbox files.
func mediaPath(ref string) (string, error) {
	rel := ref
	if strings.HasPrefix(rel, "sandbox://") {
		rel = rel[len("sandbox://"):]
	} else if strings.HasPrefix(rel, "https://") || strings.HasPrefix(rel, "http://") {
		u, err := url.Parse(rel)
		if err != nil {
			return "", fmt.Errorf("bad sandbox path: %q", ref)
		}
		rel = u.Path
	}
	rel = strings.TrimLeft(rel, "/")
	if strings.HasPrefix(rel, "media/raw/") {
		rel = rel[len("media/raw/"):]
	}
	if unq, err := url.PathUnescape(rel); err == nil {
		rel = unq
	}
	if rel == "" {
		return "", fmt.Errorf("bad sandbox path: %q", ref)
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == ".." {
			return "", fmt.Errorf("bad sandbox path: %q", ref)
		}
		// Empty segments (double slashes) are dropped, not an error.
	}
	escaped := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		escaped = append(escaped, url.PathEscape(part))
	}
	if len(escaped) == 0 {
		return "", fmt.Errorf("bad sandbox path: %q", ref)
	}
	return "/media/raw/" + strings.Join(escaped, "/"), nil
}

// Close closes the tunnel.
func (g *Gateway) Close() {
	if g.conn != nil {
		_ = g.conn.Close(websocket.StatusNormalClosure, "")
	}
}

// -- helpers ---------------------------------------------------------------

func seqOf(e Event) int64 {
	switch v := e["seq"].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func truncate(b []byte, n int) []byte {
	if len(b) > n {
		return b[:n]
	}
	return b
}

func newUUID() string {
	b := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "evx-00000000-0000-0000-0000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.BigEndian.Uint32(b[0:4]), binary.BigEndian.Uint16(b[4:6]),
		binary.BigEndian.Uint16(b[6:8]), binary.BigEndian.Uint16(b[8:10]), b[10:16])
}
