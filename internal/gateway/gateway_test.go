package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/flynn/noise"
	"google.golang.org/protobuf/proto"
)

// fakeServer is a minimal Noise responder that speaks the gateway protocol
// over a local WebSocket. It keeps an in-memory chat history: a chat.stream
// open appends the user's message and a canned assistant reply; a
// chat.history request returns the history as JSON.
type fakeServer struct {
	mu      sync.Mutex
	history []map[string]any
	seq     int64
	chunked bool // split the history response into 2 transport chunks
}

func (s *fakeServer) handler(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	ctx := context.Background()

	kp, err := noise.DH25519.GenerateKeypair(rand.Reader)
	if err != nil {
		return
	}
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:   noise.NewCipherSuite(noise.DH25519, noise.CipherAESGCM, noise.HashSHA256),
		Random:        rand.Reader,
		Pattern:       noise.HandshakeXX,
		Initiator:     false,
		StaticKeypair: kp,
	})
	if err != nil {
		return
	}
	readMsg := func() ([]byte, error) {
		_, data, err := conn.Read(ctx)
		return data, err
	}
	writeMsg := func(b []byte) error {
		return conn.Write(ctx, websocket.MessageBinary, b)
	}
	// Message 1 (initiator) -> message 2 (responder) -> message 3.
	m1, err := readMsg()
	if err != nil {
		return
	}
	if _, _, _, err := hs.ReadMessage(nil, m1); err != nil {
		return
	}
	m2, _, _, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return
	}
	if err := writeMsg(m2); err != nil {
		return
	}
	m3, err := readMsg()
	if err != nil {
		return
	}
	// Message 3 completes the handshake. Split returns (c1, c2) where c1
	// encrypts initiator -> responder and c2 responder -> initiator, so
	// the responder sends with c2 and receives with c1.
	_, recvCS, sendCS, err := hs.ReadMessage(nil, m3)
	if err != nil {
		return
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		pt, err := recvCS.Decrypt(nil, nil, data)
		if err != nil {
			return
		}
		ntf := newMessage("ingress_rev_proxy.NoiseTransportFrame")
		if err := proto.Unmarshal(pt, ntf); err != nil {
			return
		}
		sr := newMessage("hatch.noise.ServiceRequest")
		if err := proto.Unmarshal(getBytes(ntf, "payload"), sr); err != nil {
			return
		}
		sf := newMessage("hatch.noise.ServiceFrame")
		if err := proto.Unmarshal(getBytes(sr, "payload"), sf); err != nil {
			return
		}
		req := getMessage(sf, "request")
		if req == nil {
			continue
		}
		path := getString(req, "path")
		sid := getInt(sf, "stream_id")
		body := getBytes(req, "body")
		if strings.Contains(path, "/chat/stream") {
			var b struct {
				Items []struct {
					Text string `json:"text"`
				} `json:"items"`
			}
			_ = json.Unmarshal(body, &b)
			text := ""
			if len(b.Items) > 0 {
				text = b.Items[0].Text
			}
			s.mu.Lock()
			s.seq++
			s.history = append(s.history, map[string]any{
				"seq": s.seq, "event_name": "message.user",
				"payload": map[string]any{"role": "user", "display_text": text, "status": "done"},
			})
			s.seq++
			s.history = append(s.history, map[string]any{
				"seq": s.seq, "event_name": "message.assistant",
				"payload": map[string]any{"role": "assistant", "display_text": "Reply to: " + text, "status": "done"},
			})
			s.mu.Unlock()
			continue // subscriptions get no response frame
		}
		if strings.Contains(path, "/chat/history") {
			s.mu.Lock()
			events := append([]map[string]any{}, s.history...)
			s.mu.Unlock()
			raw, _ := json.Marshal(map[string]any{
				"result": map[string]any{"chat_events": events},
			})
			resp := newMessage("hatch.noise.ApplicationResponse")
			setInt32(resp, "status", 200)
			setBytes(resp, "body", raw)
			setBool(resp, "end_body", true)
			out := newMessage("hatch.noise.ServiceFrame")
			setInt(out, "stream_id", sid)
			setMessage(out, "response", resp)
			outBytes, _ := proto.Marshal(out)
			srOut := newMessage("hatch.noise.ServiceResponse")
			setBytes(srOut, "payload", outBytes)
			srBytes, _ := proto.Marshal(srOut)
			chunks := [][]byte{srBytes}
			if s.chunked && len(srBytes) > 2 {
				mid := len(srBytes) / 2
				chunks = [][]byte{srBytes[:mid], srBytes[mid:]}
			}
			for i, chunk := range chunks {
				fr := newMessage("ingress_rev_proxy.NoiseTransportFrame")
				setInt(fr, "chunk_id", 4242)
				setUint(fr, "chunk_index", uint32(i))
				setUint(fr, "total_chunks", uint32(len(chunks)))
				setBytes(fr, "payload", chunk)
				frBytes, _ := proto.Marshal(fr)
				ct, err := sendCS.Encrypt(nil, nil, frBytes)
				if err != nil {
					return
				}
				if err := conn.Write(ctx, websocket.MessageBinary, ct); err != nil {
					return
				}
			}
		}
		if strings.HasPrefix(path, "/media/raw/") {
			// A sandbox file: fixed bytes, so DownloadFile can be tested.
			resp := newMessage("hatch.noise.ApplicationResponse")
			setInt32(resp, "status", 200)
			setBytes(resp, "body", []byte{0x89, 'P', 'N', 'G'})
			setBool(resp, "end_body", true)
			out := newMessage("hatch.noise.ServiceFrame")
			setInt(out, "stream_id", sid)
			setMessage(out, "response", resp)
			outBytes, _ := proto.Marshal(out)
			srOut := newMessage("hatch.noise.ServiceResponse")
			setBytes(srOut, "payload", outBytes)
			srBytes, _ := proto.Marshal(srOut)
			fr := newMessage("ingress_rev_proxy.NoiseTransportFrame")
			setInt(fr, "chunk_id", 4242)
			setUint(fr, "chunk_index", 0)
			setUint(fr, "total_chunks", 1)
			setBytes(fr, "payload", srBytes)
			frBytes, _ := proto.Marshal(fr)
			ct, err := sendCS.Encrypt(nil, nil, frBytes)
			if err != nil {
				return
			}
			if err := conn.Write(ctx, websocket.MessageBinary, ct); err != nil {
				return
			}
		}
	}
}

func startFake(t *testing.T, chunked bool) (*fakeServer, string) {
	t.Helper()
	srv := &fakeServer{chunked: chunked}
	httpSrv := httptest.NewServer(http.HandlerFunc(srv.handler))
	t.Cleanup(httpSrv.Close)
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/v1/noise"
	return srv, wsURL
}

func TestGatewayEndToEnd(t *testing.T) {
	_, wsURL := startFake(t, false)
	gw, err := New("vm-test", "tok", wsURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer gw.Close()

	evs, err := gw.ChatHistory(15, "")
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(evs) != 0 {
		t.Fatalf("expected empty history, got %d", len(evs))
	}

	replies, err := gw.SendMessage("hola", "", 5*time.Second, 50*time.Millisecond, 200*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(replies) != 1 || replies[0].Text != "Reply to: hola" {
		t.Fatalf("replies = %+v", replies)
	}
}

func TestGatewayChunkedResponseReassembles(t *testing.T) {
	_, wsURL := startFake(t, true)
	gw, err := New("vm-test", "tok", wsURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer gw.Close()

	if err := gw.SendOnly("hola", ""); err != nil {
		t.Fatalf("sendOnly: %v", err)
	}
	evs, err := gw.ChatHistory(15, "")
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("expected 2 events, got %d: %+v", len(evs), evs)
	}
	if got := FmtEvent(evs[1]).Text; got != "Reply to: hola" {
		t.Fatalf("reply text = %q", got)
	}
}

func TestReconnectAfterDeadConnection(t *testing.T) {
	_, wsURL := startFake(t, false)
	gw, err := New("vm-test", "tok", wsURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer gw.Close()

	// Kill the tunnel the way a firewall/NAT idle kill does.
	gw.conn.Close(websocket.StatusNormalClosure, "")
	if _, err := gw.ChatHistory(15, ""); err == nil {
		t.Fatal("expected history to fail on a dead connection")
	}
	if err := gw.Reconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if _, err := gw.ChatHistory(15, ""); err != nil {
		t.Fatalf("history after reconnect: %v", err)
	}
	// A send over the fresh tunnel works too.
	if err := gw.SendOnly("hola", ""); err != nil {
		t.Fatalf("sendOnly after reconnect: %v", err)
	}
}

func TestNewRetriesOn502(t *testing.T) {
	srv, _ := startFake(t, false)
	// The edge answers 502 twice while the gateway is briefly
	// unreachable, then the tunnel opens. New must ride that out.
	var mu sync.Mutex
	fails := 2
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fails > 0 {
			fails--
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		srv.handler(w, r)
	}))
	t.Cleanup(flaky.Close)
	wsURL := "ws" + strings.TrimPrefix(flaky.URL, "http") + "/v1/noise"
	gw, err := New("vm-test", "tok", wsURL)
	if err != nil {
		t.Fatalf("dial with retries: %v", err)
	}
	defer gw.Close()
	if _, err := gw.ChatHistory(15, ""); err != nil {
		t.Fatalf("history: %v", err)
	}
}

func TestReconnectRetriesOn502(t *testing.T) {
	srv, wsURL := startFake(t, false)
	gw, err := New("vm-test", "tok", wsURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer gw.Close()
	// Kill the tunnel, then make the edge answer 502 twice before the
	// tunnel opens again. Reconnect must ride that out like New does.
	gw.conn.Close(websocket.StatusNormalClosure, "")
	var mu sync.Mutex
	fails := 2
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fails > 0 {
			fails--
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		srv.handler(w, r)
	}))
	t.Cleanup(flaky.Close)
	gw.wsURL = "ws" + strings.TrimPrefix(flaky.URL, "http") + "/v1/noise"
	if err := gw.Reconnect(); err != nil {
		t.Fatalf("reconnect with retries: %v", err)
	}
	if _, err := gw.ChatHistory(15, ""); err != nil {
		t.Fatalf("history after reconnect: %v", err)
	}
}

func TestSendMessageDoesNothingWhenBaselineFails(t *testing.T) {
	// A gateway whose history always fails must not open chat.stream.
	_, wsURL := startFake(t, false)
	gw, err := New("vm-test", "tok", wsURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer gw.Close()
	gw.conn.Close(websocket.StatusNormalClosure, "")
	if _, err := gw.SendMessage("hi", "", time.Second, 50*time.Millisecond, 100*time.Millisecond, nil); err == nil {
		t.Fatal("expected an error")
	}
}

func TestDownloadFile(t *testing.T) {
	_, wsURL := startFake(t, false)
	gw, err := New("vm-test", "tok", wsURL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer gw.Close()

	b, err := gw.DownloadFile("sandbox://workspace/screen.png")
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if len(b) != 4 || b[0] != 0x89 || b[1] != 'P' {
		t.Fatalf("bytes = %v", b)
	}
	// A /media/raw/ path and a full media URL resolve to the same file.
	if _, err := gw.DownloadFile("/media/raw/workspace/screen.png"); err != nil {
		t.Fatalf("media path: %v", err)
	}
	if _, err := gw.DownloadFile("https://vm-test.metaaivm.com/media/raw/workspace/screen.png"); err != nil {
		t.Fatalf("media url: %v", err)
	}
	if _, err := gw.DownloadFile("sandbox://../etc/passwd"); err == nil {
		t.Fatal("path traversal must be rejected")
	}
}

func TestMediaPath(t *testing.T) {
	cases := map[string]string{
		"sandbox://workspace/a b.png": "/media/raw/workspace/a%20b.png",
		"sandbox://media/raw/workspace/a.png": "/media/raw/workspace/a.png",
		"/media/raw/workspace/a.png": "/media/raw/workspace/a.png",
		"workspace/a.png": "/media/raw/workspace/a.png",
	}
	for in, want := range cases {
		got, err := mediaPath(in)
		if err != nil || got != want {
			t.Fatalf("mediaPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}
