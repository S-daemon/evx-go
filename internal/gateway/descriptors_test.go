package gateway

import (
	"testing"

	"google.golang.org/protobuf/proto"
)

func TestDescriptorsLoad(t *testing.T) {
	if len(Routes) == 0 {
		t.Fatal("no routes loaded")
	}
	for _, m := range []string{"chat.stream", "chat.history", "sessions.list"} {
		if _, ok := Routes[m]; !ok {
			t.Fatalf("route %s missing", m)
		}
	}
	if got := Routes["chat.stream"].HTTP; got != "POST" {
		t.Fatalf("chat.stream http = %q", got)
	}
}

func TestServiceFrameRoundTrip(t *testing.T) {
	req := newMessage("hatch.noise.ApplicationRequest")
	setString(req, "verb", "POST")
	setString(req, "path", "/chat/stream")
	setBytes(req, "body", []byte(`{"a":1}`))
	setBool(req, "end_body", true)
	frame := newMessage("hatch.noise.ServiceFrame")
	setInt(frame, "stream_id", 7)
	setMessage(frame, "request", req)
	raw, err := proto.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	back := newMessage("hatch.noise.ServiceFrame")
	if err := proto.Unmarshal(raw, back); err != nil {
		t.Fatal(err)
	}
	if got := getInt(back, "stream_id"); got != 7 {
		t.Fatalf("stream_id = %d", got)
	}
	if got := whichOneof(back, "kind"); got != "request" {
		t.Fatalf("kind = %q", got)
	}
	got := getMessage(back, "request")
	if getString(got, "verb") != "POST" || getString(got, "path") != "/chat/stream" {
		t.Fatalf("request = %+v", got)
	}
}

func TestNoiseTransportFrameRoundTrip(t *testing.T) {
	fr := newMessage("ingress_rev_proxy.NoiseTransportFrame")
	setInt(fr, "chunk_id", -123)
	setUint(fr, "chunk_index", 1)
	setUint(fr, "total_chunks", 3)
	setBytes(fr, "payload", []byte("abc"))
	raw, err := proto.Marshal(fr)
	if err != nil {
		t.Fatal(err)
	}
	back := newMessage("ingress_rev_proxy.NoiseTransportFrame")
	if err := proto.Unmarshal(raw, back); err != nil {
		t.Fatal(err)
	}
	if getInt(back, "chunk_id") != -123 || getUint(back, "chunk_index") != 1 ||
		getUint(back, "total_chunks") != 3 || string(getBytes(back, "payload")) != "abc" {
		t.Fatal("round trip mismatch")
	}
}
