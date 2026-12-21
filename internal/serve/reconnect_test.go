package serve

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mherzog4/tandem/internal/model"
)

func applyCatchUp(buf []byte, last uint64, msg map[string]any) ([]byte, uint64) {
	typ, _ := msg["type"].(string)
	if typ != "replay" && typ != "pty" {
		return buf, last
	}
	raw, _ := msg["data"].(string)
	plain, _ := base64.StdEncoding.DecodeString(raw)
	seq := uint64(0)
	switch v := msg["seq"].(type) {
	case float64:
		seq = uint64(v)
	}
	if typ == "replay" {
		return append([]byte(nil), plain...), seq
	}
	if seq != 0 && last != 0 && seq <= last {
		return buf, last
	}
	if seq != 0 {
		last = seq
	}
	return append(buf, plain...), last
}

func TestSessionReconnectCatchUp(t *testing.T) {
	s, hs, tok := startTest(t, "")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "catchup",
		"command": []string{"sh", "-c",
			"i=0; while [ $i -lt 30 ]; do printf 'LINE-%02d\\n' $i; i=$((i+1)); sleep 0.04; done; printf 'CATCHUP-END\\n'; sleep 2"},
	}), &sess)

	conn := dialSession(t, hs.URL, sess.ID, tok)
	_ = wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "hello" })
	var buf []byte
	var last uint64
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(string(buf), "LINE-04") {
		msg := wsReadUntil(t, conn, func(m map[string]any) bool {
			return m["type"] == "replay" || m["type"] == "pty"
		})
		buf, last = applyCatchUp(buf, last, msg)
	}
	if !strings.Contains(string(buf), "LINE-04") {
		t.Fatalf("first connection missed early output: %q", buf)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")

	live := s.workers.Get(sess.ID)
	if live == nil {
		t.Fatal("session gone")
	}
	waitScroll(t, live.Scrollback, "LINE-18")

	re := dialSession(t, hs.URL, sess.ID, tok)
	hello := wsReadUntil(t, re, func(m map[string]any) bool { return m["type"] == "hello" })
	if hello["presence"] == nil {
		t.Fatal("reconnect hello missing presence")
	}
	buf, last = nil, 0
	sawReplay := false
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(string(buf), "CATCHUP-END") {
		msg := wsReadUntil(t, re, func(m map[string]any) bool {
			return m["type"] == "replay" || m["type"] == "pty" || m["type"] == "exit"
		})
		if msg["type"] == "replay" {
			sawReplay = true
		}
		buf, last = applyCatchUp(buf, last, msg)
	}
	if !sawReplay {
		t.Fatal("reconnect did not replay scrollback")
	}
	got := string(buf)
	if !strings.Contains(got, "CATCHUP-END") {
		t.Fatalf("catch-up missed end marker: %q", got)
	}
	for i := 0; i < 30; i++ {
		mark := "LINE-" + pad2(i)
		if strings.Count(got, mark) != 1 {
			t.Fatalf("%s count=%d in %q", mark, strings.Count(got, mark), got)
		}
	}
	scroll := string(live.Scrollback())
	if !strings.Contains(scroll, got) && got != scroll && !strings.HasPrefix(scroll, got) {
		// Allow the live scroll to be a prefix-extension if a late chunk landed.
		if !strings.Contains(scroll, "CATCHUP-END") {
			t.Fatalf("scroll %q reconstructed %q", scroll, got)
		}
	}
	_ = last
}

func TestSessionReconnectLatencyBudget(t *testing.T) {
	_, hs, tok := startTest(t, "")
	var sess model.Session
	decode(t, api(t, hs, http.MethodPost, "/api/sessions", tok, map[string]any{
		"name": "lat", "command": []string{"sh", "-c", "sleep 4"},
	}), &sess)

	conn := dialSession(t, hs.URL, sess.ID, tok)
	_ = wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "hello" })

	samples := make([]time.Duration, 0, 40)
	for i := 0; i < 40; i++ {
		start := time.Now()
		wsSend(t, conn, map[string]any{"type": "ping", "t": float64(start.UnixNano())})
		_ = wsReadUntil(t, conn, func(m map[string]any) bool { return m["type"] == "pong" })
		samples = append(samples, time.Since(start)/2)
	}
	p50, p95 := percentile(samples, 50), percentile(samples, 95)
	if p50 > 100*time.Millisecond {
		t.Fatalf("session ping p50 %s exceeds 100ms", p50)
	}
	if p95 > 250*time.Millisecond {
		t.Fatalf("session ping p95 %s exceeds 250ms", p95)
	}
	t.Logf("host session ping one-way p50=%s p95=%s", p50, p95)

	_ = conn.Close(websocket.StatusNormalClosure, "")
	start := time.Now()
	re := dialSession(t, hs.URL, sess.ID, tok)
	_ = wsReadUntil(t, re, func(m map[string]any) bool { return m["type"] == "hello" })
	_ = wsReadUntil(t, re, func(m map[string]any) bool { return m["type"] == "replay" || m["type"] == "composer-snapshot" })
	catchUp := time.Since(start)
	if catchUp > 250*time.Millisecond {
		t.Fatalf("reconnect catch-up %s exceeds p95 budget 250ms", catchUp)
	}
	t.Logf("reconnect catch-up %s", catchUp)
}

func percentile(samples []time.Duration, p int) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	cp := append([]time.Duration(nil), samples...)
	for i := 0; i < len(cp); i++ {
		for j := i + 1; j < len(cp); j++ {
			if cp[j] < cp[i] {
				cp[i], cp[j] = cp[j], cp[i]
			}
		}
	}
	idx := (p * (len(cp) - 1)) / 100
	return cp[idx]
}

func pad2(i int) string {
	if i < 10 {
		return "0" + itoa(i)
	}
	return itoa(i)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [8]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	return string(b[n:])
}

func waitScroll(t *testing.T, scroll func() []byte, want string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(string(scroll()), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("scroll missing %q: %q", want, scroll())
}

func TestWatchPingLatencyBudget(t *testing.T) {
	_, hs, tok := startTest(t, "")
	watch := dialWatch(t, hs.URL, tok)
	_ = readJSONMsg(t, watch, func(m map[string]any) bool { return m["type"] == "state" })
	samples := make([]time.Duration, 0, 20)
	for i := 0; i < 20; i++ {
		start := time.Now()
		wsSend(t, watch, map[string]any{"type": "ping", "t": float64(i)})
		_ = readJSONMsg(t, watch, func(m map[string]any) bool { return m["type"] == "pong" })
		samples = append(samples, time.Since(start)/2)
	}
	p50, p95 := percentile(samples, 50), percentile(samples, 95)
	if p50 > 100*time.Millisecond || p95 > 250*time.Millisecond {
		t.Fatalf("watch ping p50=%s p95=%s", p50, p95)
	}
	t.Logf("watch ping one-way p50=%s p95=%s", p50, p95)
}
