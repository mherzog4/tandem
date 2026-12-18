package hostlink

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/e2e"
	"github.com/mherzog4/tandem/internal/relay"
	"github.com/mherzog4/tandem/internal/room"
)

type testSession struct {
	wsBase string
	link   *Link
	cipher *e2e.Cipher
	id     string
}

func newTestSession(t *testing.T) *testSession {
	t.Helper()
	srv := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(srv.Close)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	link, err := Connect(ctx, wsBase)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { link.Close() })

	frag := link.JoinURL[strings.Index(link.JoinURL, "#")+1:]
	key, err := e2e.DecodeKey(strings.TrimPrefix(frag, e2e.FragmentParam+"="))
	if err != nil {
		t.Fatalf("join URL fragment key: %v", err)
	}
	cipher, _ := e2e.NewCipher(key)
	id := link.JoinURL[strings.LastIndex(link.JoinURL, "/s/")+3 : strings.Index(link.JoinURL, "#")]
	return &testSession{wsBase: wsBase, link: link, cipher: cipher, id: id}
}

func (ts *testSession) joinGuest(t *testing.T, name string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	guest, _, err := websocket.Dial(ctx, ts.wsBase+"/ws/join/"+ts.id+"?name="+name, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { guest.Close(websocket.StatusNormalClosure, "") })
	return guest
}

// readFrame reads binary frames until one decrypts with the wanted kind.
func (ts *testSession) readFrame(t *testing.T, guest *websocket.Conn, wantKind byte) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		typ, data, err := guest.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ != websocket.MessageBinary {
			continue
		}
		plain, err := ts.cipher.Open(data)
		if err != nil {
			t.Fatalf("guest cannot open frame: %v", err)
		}
		if plain[0] == wantKind {
			return plain[1:]
		}
	}
}

func TestEndToEndEncryption(t *testing.T) {
	ts := newTestSession(t)
	guest := ts.joinGuest(t, "g")

	if _, err := ts.link.Write([]byte("secret terminal bytes")); err != nil {
		t.Fatal(err)
	}
	body := ts.readFrame(t, guest, FramePTY)
	if string(body) != "secret terminal bytes" {
		t.Fatalf("guest got %q", body)
	}

	// Guest -> host: sealed frame decrypts into Incoming.
	ctx := context.Background()
	if err := guest.Write(ctx, websocket.MessageBinary, ts.cipher.Seal([]byte("crdt-op"))); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ts.link.Incoming:
		if string(got.Data) != "crdt-op" || got.From == "" {
			t.Fatalf("incoming = %q from %q (want a tagged frame)", got.Data, got.From)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for guest frame")
	}

	// Forged/unsealed guest frame never reaches Incoming.
	if err := guest.Write(ctx, websocket.MessageBinary, []byte("raw garbage")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ts.link.Incoming:
		t.Fatalf("forged frame delivered: %q", got)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestGuestJoinReplaysScrollback: a guest arriving after output was
// produced still sees history (NFR3 guest-refresh case).
func TestGuestJoinReplaysScrollback(t *testing.T) {
	ts := newTestSession(t)
	if _, err := ts.link.Write([]byte("before-join output")); err != nil {
		t.Fatal(err)
	}

	guest := ts.joinGuest(t, "late")
	body := ts.readFrame(t, guest, FrameReplay)
	if !strings.Contains(string(body), "before-join output") {
		t.Fatalf("replay missing scrollback, got %q", body)
	}
}

// TestWriteNeverBlocks: writes with no relay consumer return promptly,
// so a relay outage can't freeze the host PTY tee.
func TestWriteNeverBlocks(t *testing.T) {
	ts := newTestSession(t)
	done := make(chan struct{})
	go func() {
		for i := 0; i < outboundBuf*3; i++ {
			_, _ = ts.link.Write([]byte("frame"))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Write blocked under backpressure")
	}
}

// TestShutterDropsOutput: shuttered output reaches neither live guests
// nor the scrollback replay (FR4).
func TestShutterDropsOutput(t *testing.T) {
	ts := newTestSession(t)
	guest := ts.joinGuest(t, "g")

	ts.link.Write([]byte("public "))
	ts.link.SetShuttered(true)
	ts.link.Write([]byte("SECRET"))
	ts.link.SetShuttered(false) // triggers replay
	ts.link.Write([]byte(" more-public"))

	// The join itself may enqueue an early (possibly empty) replay; scan
	// replays until the unshutter one arrives, ensuring none leak.
	for {
		body := ts.readFrame(t, guest, FrameReplay)
		if strings.Contains(string(body), "SECRET") {
			t.Fatalf("shuttered content leaked into replay: %q", body)
		}
		if strings.Contains(string(body), "public") {
			break
		}
	}

	// Live PTY frames after unshutter flow again; SECRET never appears.
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("never saw post-shutter output")
		default:
		}
		got := ts.readFrame(t, guest, FramePTY)
		if strings.Contains(string(got), "SECRET") {
			t.Fatalf("shuttered content leaked live: %q", got)
		}
		if strings.Contains(string(got), "more-public") {
			return
		}
	}
}

// TestPingEcho: sealed guest pings come back as pongs carrying the same
// timestamp, without reaching Incoming (FR3 probe path).
func TestPingEcho(t *testing.T) {
	ts := newTestSession(t)
	guest := ts.joinGuest(t, "g")

	ping := append([]byte{FrameCtrl}, []byte(`{"type":"ping","t":123.456}`)...)
	ctx := context.Background()
	if err := guest.Write(ctx, websocket.MessageBinary, ts.cipher.Seal(ping)); err != nil {
		t.Fatal(err)
	}
	body := ts.readFrame(t, guest, FrameCtrl)
	if !strings.Contains(string(body), `"pong"`) || !strings.Contains(string(body), "123.456") {
		t.Fatalf("bad pong: %q", body)
	}
	select {
	case got := <-ts.link.Incoming:
		t.Fatalf("ping leaked to Incoming: %q", got)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestPresenceHookNamesGuests: join and leave both reach OnPresence with
// the guest's name, which the host CLI hands to triggers.
func TestPresenceHookNamesGuests(t *testing.T) {
	ts := newTestSession(t)
	got := make(chan string, 4)
	conns := make(chan string, 4)
	ts.link.OnPresence = func(event, name, conn string) { got <- event + ":" + name; conns <- conn }

	guest := ts.joinGuest(t, "dana")
	guest.Close(websocket.StatusNormalClosure, "")

	for _, want := range []string{"join:dana", "leave:dana"} {
		select {
		case g := <-got:
			if g != want {
				t.Fatalf("got %q, want %q", g, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout waiting for %q", want)
		}
	}
	if join, leave := <-conns, <-conns; join == "" || join != leave {
		t.Fatalf("join/leave conn IDs %q/%q: want the same non-empty ID", join, leave)
	}
}

// TestRoomLinkIsStableAndOwned: the same claim gets the same link, a
// second live host for the room is refused, and an unowned ID can't be
// hosted by a guest who only knows it.
func TestRoomLinkIsStableAndOwned(t *testing.T) {
	srv := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(srv.Close)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	claim := strings.Repeat("c", room.MinClaimLen)
	key := e2e.NewKey()
	a, err := ConnectRoom(ctx, wsBase, claim, key)
	if err != nil {
		t.Fatal(err)
	}
	want := "http://relay.test/s/" + room.ID(claim) + "#" + e2e.FragmentParam + "=" + e2e.EncodeKey(key)
	if a.JoinURL != want {
		t.Fatalf("join URL %q, want %q", a.JoinURL, want)
	}
	if _, err := ConnectRoom(ctx, wsBase, claim, key); err == nil {
		t.Fatal("second live host for the same room was accepted")
	}
	if _, err := ConnectRoom(ctx, wsBase, room.ID(claim), key); err == nil {
		t.Fatal("room ID accepted as a claim")
	}
	resp, err := http.Get(srv.URL + "/live/" + room.ID(claim))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("live check: %v %v", resp, err)
	}
	a.Close()
}

func TestTailSince(t *testing.T) {
	ts := newTestSession(t)
	_, _ = ts.link.Write([]byte("old prompt "))
	m := ts.link.Mark()
	if got := ts.link.TailSince(m, 100); len(got) != 0 {
		t.Fatalf("nothing after mark, got %q", got)
	}
	_, _ = ts.link.Write([]byte("new output"))
	if got := string(ts.link.TailSince(m, 100)); got != "new output" {
		t.Fatalf("got %q", got)
	}
	if got := string(ts.link.TailSince(m, 3)); got != "put" {
		t.Fatalf("cap not applied: %q", got)
	}
}
