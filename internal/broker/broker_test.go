package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/e2e"
	"github.com/mherzog4/tandem/internal/hostlink"
	"github.com/mherzog4/tandem/internal/relay"
)

func setup(t *testing.T, configure ...func(*Broker)) (guest *websocket.Conn, cipher *e2e.Cipher, b *Broker) {
	t.Helper()
	srv := httptest.NewServer(relay.NewServer("http://relay.test"))
	t.Cleanup(srv.Close)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	link, err := hostlink.Connect(ctx, wsBase)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { link.Close() })
	b = New(link)
	for _, f := range configure {
		f(b) // before Run and before any guest joins, as in main
	}
	link.OnPresence = func(event, name, conn string) {
		if event == "join" {
			testConns.Store(fmt.Sprintf("%p/%s", b, name), conn)
		}
	}
	go b.Run()

	frag := link.JoinURL[strings.Index(link.JoinURL, "#")+1:]
	key, _ := e2e.DecodeKey(strings.TrimPrefix(frag, e2e.FragmentParam+"="))
	cipher, _ = e2e.NewCipher(key)
	id := link.JoinURL[strings.LastIndex(link.JoinURL, "/s/")+3 : strings.Index(link.JoinURL, "#")]
	joinURLs.Store(b, wsBase+"/ws/join/"+id+"?name=")
	return join(t, b, "m"), cipher, b
}

// joinURLs holds each test broker's guest join URL (name appended).
var joinURLs sync.Map

// join connects another guest browser tab (its own relay connection).
func join(t *testing.T, b *Broker, name string) *websocket.Conn {
	t.Helper()
	base, _ := joinURLs.Load(b)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	guest, _, err := websocket.Dial(ctx, base.(string)+name, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { guest.Close(websocket.StatusNormalClosure, "") })
	return guest
}

func send(t *testing.T, guest *websocket.Conn, cipher *e2e.Cipher, msg string) {
	t.Helper()
	frame := append([]byte{hostlink.FrameCtrl}, []byte(msg)...)
	if err := guest.Write(context.Background(), websocket.MessageBinary, cipher.Seal(frame)); err != nil {
		t.Fatal(err)
	}
}

// readCtrl reads control frames until one whose type matches.
func readCtrl(t *testing.T, guest *websocket.Conn, cipher *e2e.Cipher, wantType string) map[string]any {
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
		plain, err := cipher.Open(data)
		if err != nil || plain[0] != hostlink.FrameCtrl {
			continue
		}
		var m map[string]any
		if json.Unmarshal(plain[1:], &m) == nil && m["type"] == wantType {
			return m
		}
	}
}

func TestOpAppliedAndBroadcast(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot") // join snapshot

	send(t, guest, cipher, `{"type":"op","op":{"author":"m","baseRev":0,"pos":0,"ins":"a claim can be reopened"}}`)
	m := readCtrl(t, guest, cipher, "composer-op")
	op := m["op"].(map[string]any)
	if op["ins"] != "a claim can be reopened" || op["rev"].(float64) != 1 {
		t.Fatalf("bad broadcast op: %v", op)
	}
	if b.Doc.Text() != "a claim can be reopened" {
		t.Fatalf("doc = %q", b.Doc.Text())
	}
}

func TestUndoAndCursorRelay(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")

	send(t, guest, cipher, `{"type":"op","op":{"author":"m","baseRev":0,"pos":0,"ins":"oops"}}`)
	readCtrl(t, guest, cipher, "composer-op")
	send(t, guest, cipher, `{"type":"undo","author":"m"}`)
	readCtrl(t, guest, cipher, "composer-op")
	if b.Doc.Text() != "" {
		t.Fatalf("doc after undo = %q", b.Doc.Text())
	}

	send(t, guest, cipher, `{"type":"cursor","author":"m","pos":3}`)
	c := readCtrl(t, guest, cipher, "cursor")
	if c["author"] != "m" || c["pos"].(float64) != 3 {
		t.Fatalf("cursor relay = %v", c)
	}
}

// TestAllowlistDropsGarbage: unknown types, malformed JSON, non-ctrl
// frames, and anonymous ops are counted and never crash or mutate.
func TestAllowlistDropsGarbage(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")

	garbage := []string{
		`{"type":"submit"}`,
		`{"type":"exec","cmd":"rm -rf /"}`,
		`not json at all`,
		`{"type":"op"}`,
		`{"type":"op","op":{"baseRev":0,"pos":0,"ins":"anon"}}`,
		`{"type":"undo"}`,
	}
	for _, g := range garbage {
		send(t, guest, cipher, g)
	}
	// Raw PTY-kind frame from a guest is also dropped.
	frame := append([]byte{hostlink.FramePTY}, []byte("fake terminal output")...)
	_ = guest.Write(context.Background(), websocket.MessageBinary, cipher.Seal(frame))

	deadline := time.Now().Add(5 * time.Second)
	want := int64(len(garbage) + 1)
	for b.Dropped.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("dropped = %d, want %d", b.Dropped.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b.Doc.Text() != "" {
		t.Fatalf("garbage mutated doc: %q", b.Doc.Text())
	}
}

// TestOversizedInsertDropped: memory-abuse ops are rejected by the cap.
func TestOversizedInsertDropped(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")

	big := strings.Repeat("x", 17<<10)
	send(t, guest, cipher, `{"type":"op","op":{"author":"m","baseRev":0,"pos":0,"ins":"`+big+`"}}`)
	deadline := time.Now().Add(5 * time.Second)
	for b.Dropped.Load() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("oversized op not dropped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b.Doc.Text() != "" {
		t.Fatal("oversized op mutated doc")
	}
}

func TestHighlightAndReactRelay(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")

	send(t, guest, cipher, `{"type":"highlight","author":"m","x":0.5,"y":0.25}`)
	h := readCtrl(t, guest, cipher, "highlight")
	if h["x"].(float64) != 0.5 || h["author"] != "m" {
		t.Fatalf("highlight relay = %v", h)
	}

	send(t, guest, cipher, `{"type":"react","author":"m","emoji":"👍"}`)
	r := readCtrl(t, guest, cipher, "react")
	if r["emoji"] != "👍" {
		t.Fatalf("react relay = %v", r)
	}

	// Out-of-bounds highlight and oversized emoji are dropped.
	before := b.Dropped.Load()
	send(t, guest, cipher, `{"type":"highlight","author":"m","x":7.5,"y":0.2}`)
	send(t, guest, cipher, `{"type":"react","author":"m","emoji":"aaaaaaaaaaaaaaaaaa"}`)
	deadline := time.Now().Add(5 * time.Second)
	for b.Dropped.Load() < before+2 {
		if time.Now().After(deadline) {
			t.Fatalf("junk not dropped: %d", b.Dropped.Load()-before)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBoardLifecycleViaBroker(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")

	// The join itself broadcasts an (empty) board snapshot; scan until
	// the state we caused appears.
	boardUntil := func(pred func([]any) bool) []any {
		deadline := time.Now().Add(5 * time.Second)
		for {
			if time.Now().After(deadline) {
				t.Fatal("timeout waiting for board state")
			}
			st := readCtrl(t, guest, cipher, "board-state")
			cards, _ := st["cards"].([]any)
			if cards == nil {
				cards = []any{}
			}
			if pred(cards) {
				return cards
			}
		}
	}

	send(t, guest, cipher, `{"type":"board-add","cardType":"event","text":"ClaimDenied","author":"m"}`)
	cards := boardUntil(func(c []any) bool { return len(c) == 1 })
	id := cards[0].(map[string]any)["id"].(string)

	send(t, guest, cipher, `{"type":"board-edit","id":"`+id+`","text":"ClaimDenied by adjuster","author":"p"}`)
	boardUntil(func(c []any) bool {
		return len(c) == 1 && c[0].(map[string]any)["text"] == "ClaimDenied by adjuster"
	})

	send(t, guest, cipher, `{"type":"board-del","id":"`+id+`","author":"m"}`)
	boardUntil(func(c []any) bool { return len(c) == 0 })

	// Junk: bad type, empty text.
	before := b.Dropped.Load()
	send(t, guest, cipher, `{"type":"board-add","cardType":"stickynote","text":"x","author":"m"}`)
	send(t, guest, cipher, `{"type":"board-add","cardType":"event","text":"","author":"m"}`)
	deadline := time.Now().Add(5 * time.Second)
	for b.Dropped.Load() < before+2 {
		if time.Now().After(deadline) {
			t.Fatal("board junk not dropped")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestConfirmRequiresHostToken: guests cannot confirm or alias; the
// host capability token gates both (FR13).
func TestConfirmRequiresHostToken(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")

	send(t, guest, cipher, `{"type":"board-add","cardType":"event","text":"ClaimDenied","author":"m"}`)
	var id string
	deadline := time.Now().Add(5 * time.Second)
	for id == "" {
		if time.Now().After(deadline) {
			t.Fatal("no card")
		}
		st := readCtrl(t, guest, cipher, "board-state")
		if cards, _ := st["cards"].([]any); len(cards) == 1 {
			id = cards[0].(map[string]any)["id"].(string)
		}
	}

	// No token / wrong token: dropped, card stays proposed.
	before := b.Dropped.Load()
	send(t, guest, cipher, `{"type":"board-confirm","id":"`+id+`","author":"m"}`)
	send(t, guest, cipher, `{"type":"board-confirm","id":"`+id+`","author":"m","token":"guessed"}`)
	send(t, guest, cipher, `{"type":"board-alias","id":"`+id+`","text":"Sneaky","author":"m","token":""}`)
	for b.Dropped.Load() < before+3 {
		if time.Now().After(deadline) {
			t.Fatal("unauthorized confirms not dropped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b.Board.Cards()[0].State != "proposed" {
		t.Fatal("card confirmed without host token")
	}

	// Correct token confirms and sets the alias.
	send(t, guest, cipher, `{"type":"board-confirm","id":"`+id+`","author":"host","token":"`+b.HostToken+`"}`)
	send(t, guest, cipher, `{"type":"board-alias","id":"`+id+`","text":"ClaimDeniedEvent","author":"host","token":"`+b.HostToken+`"}`)
	for {
		if time.Now().After(deadline) {
			t.Fatal("confirm with token failed")
		}
		c := b.Board.Cards()[0]
		if c.State == "confirmed" && c.CodeName == "ClaimDeniedEvent" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestControlHandoff: only the granted tab's secret submits; a guest
// that knows the public hash (or claims the same name) cannot.
func TestControlHandoff(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")
	got := make(chan string, 4)
	b.OnControlSubmit = func(who string) { got <- who }

	secret := "tab-secret-1"
	sum := sha256.Sum256([]byte(secret))
	id := hex.EncodeToString(sum[:])
	send(t, guest, cipher, `{"type":"hello","author":"m","token":"`+id+`"}`)
	deadline := time.Now().Add(5 * time.Second)
	for b.CycleControl() != "m" {
		if time.Now().After(deadline) {
			t.Fatal("hello never registered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Skip the empty join-time and pre-hello control states.
	for m := readCtrl(t, guest, cipher, "control"); m["id"] != id; m = readCtrl(t, guest, cipher, "control") {
	}

	send(t, guest, cipher, `{"type":"submit","author":"m","token":"`+id+`"}`) // hash, not secret
	send(t, guest, cipher, `{"type":"submit","author":"m","token":"wrong"}`)
	send(t, guest, cipher, `{"type":"submit","author":"m","token":"`+secret+`"}`)
	select {
	case who := <-got:
		if who != "m" {
			t.Fatalf("submit by %q", who)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("granted submit never fired")
	}
	select {
	case who := <-got:
		t.Fatalf("forged submit fired for %q", who)
	case <-time.After(200 * time.Millisecond):
	}

	// Leaving revokes; a later submit with the real secret is dropped.
	b.Leave("m", connOf(t, b, "m"))
	if b.ControlHolder() != "" {
		t.Fatal("control not revoked on leave")
	}
	send(t, guest, cipher, `{"type":"submit","author":"m","token":"`+secret+`"}`)
	select {
	case who := <-got:
		t.Fatalf("revoked submit fired for %q", who)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestRTCSignalAuthenticatesSender: voice signals carry the sender's
// registered tab and name, never its secret, and an unknown secret (or a
// rename attempt via hello) is dropped.
func TestRTCSignalAuthenticatesSender(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")
	secret := "tab-secret-rtc"
	sum := sha256.Sum256([]byte(secret))
	id := hex.EncodeToString(sum[:])
	send(t, guest, cipher, `{"type":"hello","author":"m","token":"`+id+`"}`)
	send(t, guest, cipher, `{"type":"hello","author":"mallory","token":"`+id+`"}`) // rename: dropped
	send(t, guest, cipher, `{"type":"rtc","author":"x","token":"not-registered","to":"*","text":"{}"}`)
	send(t, guest, cipher, `{"type":"rtc","author":"spoofed","token":"`+secret+`","to":"*","text":"{\"join\":true}"}`)

	m := readCtrl(t, guest, cipher, "rtc")
	if m["from"] != id || m["author"] != "m" || m["to"] != "*" || m["signal"] != `{"join":true}` {
		t.Fatalf("rtc broadcast = %v", m)
	}
	for k, v := range m {
		if v == secret {
			t.Fatalf("secret leaked in field %q", k)
		}
	}
	if b.Dropped.Load() < 2 {
		t.Fatalf("dropped = %d, want the rename and the unknown sender", b.Dropped.Load())
	}
}

// TestControlKeysNeedGrant: raw keys reach the host hook only from the
// tab holding control.
func TestControlKeysNeedGrant(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")
	got := make(chan string, 4)
	b.OnControlKeys = func(who, data string) { got <- who + ":" + data }
	secret := "tab-secret-keys"
	sum := sha256.Sum256([]byte(secret))
	id := hex.EncodeToString(sum[:])
	send(t, guest, cipher, `{"type":"hello","author":"m","token":"`+id+`"}`)
	send(t, guest, cipher, `{"type":"keys","author":"m","token":"`+secret+`","text":"ls"}`) // not granted yet
	deadline := time.Now().Add(5 * time.Second)
	for b.CycleControl() != "m" {
		if time.Now().After(deadline) {
			t.Fatal("hello never registered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	send(t, guest, cipher, `{"type":"keys","author":"m","token":"`+secret+`","text":"\u001b[M !!"}`)
	select {
	case g := <-got:
		if g != "m:\x1b[M !!" {
			t.Fatalf("got %q (the ungranted keys must not arrive)", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("granted keys never arrived")
	}
}

// TestDesktopControl: only a hello that carries the real host token marks
// the desktop tab, and desk events need the control grant.
func TestDesktopControl(t *testing.T) {
	guest, cipher, b := setup(t, func(b *Broker) { b.Desktop = true })
	readCtrl(t, guest, cipher, "composer-snapshot")
	got := make(chan string, 4)
	b.OnControlDesktop = func(who, ev string) { got <- who + ":" + ev }
	tab := func(secret string) string { s := sha256.Sum256([]byte(secret)); return hex.EncodeToString(s[:]) }

	// A guest claiming the host tab with a wrong token is not advertised.
	send(t, guest, cipher, `{"type":"hello","author":"eve","token":"`+tab("eve")+`","text":"not-the-token"}`)
	hostTab := join(t, b, "host") // the host's browser tab is its own connection
	send(t, hostTab, cipher, `{"type":"hello","author":"host","token":"`+tab("host")+`","text":"`+b.HostToken+`"}`)
	for {
		if m := readCtrl(t, guest, cipher, "control"); m["desktop"] == tab("host") {
			break
		}
	}
	ev := `{\"t\":\"move\",\"x\":0.5,\"y\":0.5}`
	send(t, guest, cipher, `{"type":"desk","author":"eve","token":"eve","text":"`+ev+`"}`) // not granted
	for b.CycleControl() != "eve" {
		time.Sleep(10 * time.Millisecond)
	}
	send(t, guest, cipher, `{"type":"desk","author":"eve","token":"eve","text":"`+ev+`"}`)
	select {
	case g := <-got:
		if g != `eve:{"t":"move","x":0.5,"y":0.5}` {
			t.Fatalf("got %q (the ungranted event must not arrive)", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("granted desk event never arrived")
	}
	if !b.Leave("eve", connOf(t, b, "m")) {
		t.Fatal("Leave must report the revoked controller")
	}
}

// testConns records each test guest's relay connection ID by broker and
// name, from the join presence event.
var testConns sync.Map

func connOf(t *testing.T, b *Broker, name string) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if c, ok := testConns.Load(fmt.Sprintf("%p/%s", b, name)); ok {
			return c.(string)
		}
	}
	t.Fatalf("no join presence for %q", name)
	return ""
}

// TestTabsBoundToConnections: one tab per relay connection, a secret only
// works on the connection that announced it, and a leave removes only the
// leaving connection's tab, even when another guest claims the same name.
func TestTabsBoundToConnections(t *testing.T) {
	ana, cipher, b := setup(t)
	readCtrl(t, ana, cipher, "composer-snapshot")
	got := make(chan string, 4)
	b.OnControlSubmit = func(who string) { got <- who }
	tab := func(secret string) string { s := sha256.Sum256([]byte(secret)); return hex.EncodeToString(s[:]) }
	waitTabs := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			b.ctl.mu.Lock()
			have := len(b.ctl.tabs)
			b.ctl.mu.Unlock()
			if have == n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("have %d tabs, want %d", have, n)
			}
		}
	}

	// A second hello on the same connection can't add a tab: no crowding.
	send(t, ana, cipher, `{"type":"hello","author":"m","token":"`+tab("a1")+`"}`)
	send(t, ana, cipher, `{"type":"hello","author":"m","token":"`+tab("a2")+`"}`)
	twin := join(t, b, "m") // another guest who claims the same name
	send(t, twin, cipher, `{"type":"hello","author":"m","token":"`+tab("t1")+`"}`)
	waitTabs(2)

	// Grant ana's tab. Its secret sent from the twin's connection is
	// refused; from ana's own connection it works.
	for b.CycleControl() != "m" {
		time.Sleep(10 * time.Millisecond)
	}
	send(t, twin, cipher, `{"type":"submit","author":"m","token":"a1"}`)
	select {
	case <-got:
		t.Fatal("secret worked from another connection")
	case <-time.After(300 * time.Millisecond):
	}
	send(t, ana, cipher, `{"type":"submit","author":"m","token":"a1"}`)
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("granted submit never arrived")
	}

	// The twin leaving under the same name keeps ana's tab and control.
	// (Presence arrives in order, so the latest "m" join is the twin's.)
	if b.Leave("m", connOf(t, b, "m")) || b.ControlHolder() != "m" {
		t.Fatal("the twin's leave revoked ana's control")
	}
	waitTabs(1)
}

func TestGateDropsDeniedOps(t *testing.T) {
	guest, cipher, b := setup(t, func(b *Broker) {
		b.Gate = func(from, msgType, author string) bool {
			return msgType != "op"
		}
	})
	readCtrl(t, guest, cipher, "composer-snapshot")
	send(t, guest, cipher, `{"type":"op","op":{"author":"m","baseRev":0,"pos":0,"ins":"nope"}}`)
	time.Sleep(150 * time.Millisecond)
	if b.Doc.Text() != "" {
		t.Fatalf("gated op applied: %q", b.Doc.Text())
	}
	if b.Dropped.Load() == 0 {
		t.Fatal("expected drop count")
	}
}

func TestSyncControlGrantsRegisteredTabOnly(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")
	secret := "tab-secret-sync"
	sum := sha256.Sum256([]byte(secret))
	id := hex.EncodeToString(sum[:])
	send(t, guest, cipher, `{"type":"hello","author":"m","token":"`+id+`"}`)
	deadline := time.Now().Add(5 * time.Second)
	for b.CycleControl() != "m" {
		if time.Now().After(deadline) {
			t.Fatal("hello never registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	b.TakeControl()
	got := make(chan string, 1)
	b.OnControlSubmit = func(who string) { got <- who }
	b.SyncControl(id, "m", "")
	if b.ControlID() != id || b.ControlHolder() != "m" {
		t.Fatalf("holder %q id %q", b.ControlHolder(), b.ControlID())
	}
	send(t, guest, cipher, `{"type":"submit","author":"m","token":"`+secret+`"}`)
	select {
	case who := <-got:
		if who != "m" {
			t.Fatalf("submit from %q", who)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("granted submit did not fire")
	}
	b.SyncControl("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "local", "")
	if b.ControlID() != "" {
		t.Fatal("unregistered local holder must clear the relay grant")
	}
	send(t, guest, cipher, `{"type":"submit","author":"m","token":"`+secret+`"}`)
	select {
	case who := <-got:
		t.Fatalf("cleared submit fired for %q", who)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestChatDroppedWithoutHostHandler(t *testing.T) {
	guest, cipher, b := setup(t)
	readCtrl(t, guest, cipher, "composer-snapshot")
	send(t, guest, cipher, `{"type":"chat","author":"m","text":"hello"}`)
	time.Sleep(150 * time.Millisecond)
	if b.Dropped.Load() == 0 {
		t.Fatal("classic session accepted chat")
	}
}

func TestChatHandlerNeverTouchesComposer(t *testing.T) {
	got := make(chan string, 1)
	guest, cipher, b := setup(t, func(b *Broker) {
		b.OnChat = func(from, author, text string) bool {
			got <- text
			return true
		}
	})
	readCtrl(t, guest, cipher, "composer-snapshot")
	send(t, guest, cipher, `{"type":"chat","author":"m","text":"room only"}`)
	select {
	case text := <-got:
		if text != "room only" {
			t.Fatalf("chat text %q", text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("chat handler never fired")
	}
	if b.Doc.Text() != "" {
		t.Fatalf("chat reached the composer: %q", b.Doc.Text())
	}
}
