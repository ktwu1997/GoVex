package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	goxrouter "github.com/newoxanamerym/GoVex/pkg/router"
	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

type counterTestComp struct {
	ctx   *goxrt.Context
	count int
	label string
}

func (c *counterTestComp) Render(w io.Writer) error {
	c.ctx.RegisterBinder("label", func(v string) { c.label = v })
	c.ctx.RegisterHandler("inc", func(_ []any) { c.count++ })
	c.ctx.RegisterHandler("ask", func(_ []any) {
		res := goxrt.EvalJS[string](c.ctx, `window.prompt("Name?")`, nil)
		if res != "" {
			c.label = res
		}
	})
	_, err := fmt.Fprintf(w, `<div><span>%s:%d</span><button data-gox-on-click="inc">+1</button></div>`, c.label, c.count)
	return err
}

func TestSSRAndClientJS(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 42, label: "GoX"}
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<span>GoX:42</span>") || !strings.Contains(body, `/_gox/client.js`) || !strings.Contains(body, "html,body{margin:0;padding:0}") {
		t.Fatalf("unexpected SSR HTML: %s", body)
	}
	if strings.Contains(body, `data-gox-dev="1"`) {
		t.Fatalf("did not expect data-gox-dev attribute in production mode: %s", body)
	}

	app.DevMode = true
	recDev := httptest.NewRecorder()
	app.ServeHTTP(recDev, req)
	if !strings.Contains(recDev.Body.String(), `<div id="gox-root" data-gox-dev="1" data-gox-state="connecting">`) {
		t.Fatalf("expected data-gox-dev=\"1\" when DevMode is true, got: %s", recDev.Body.String())
	}

	reqJS := httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil)
	recJS := httptest.NewRecorder()
	app.ServeHTTP(recJS, reqJS)
	if recJS.Code != http.StatusOK || !strings.Contains(recJS.Body.String(), "morphRoot") {
		t.Fatalf("unexpected /_gox/client.js response: status=%d", recJS.Code)
	}
}

// TestConnectionStateAndReconnectJitter checks the SSR root starts in the
// "connecting" state and that client.js tracks the WebSocket lifecycle on
// data-gox-state, announces it with gox:connection, and jitters its backoff.
func TestConnectionStateAndReconnectJitter(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "GoX"}
	})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), `<div id="gox-root" data-gox-state="connecting">`) {
		t.Fatalf("expected SSR root with data-gox-state=\"connecting\", got: %s", rec.Body.String())
	}

	recJS := httptest.NewRecorder()
	app.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil))
	js := recJS.Body.String()
	for _, marker := range []string{
		"root.dataset.goxState = state",
		`new CustomEvent("gox:connection", { detail: { state } })`,
		`setState(isReconnect ? "reconnecting" : "connecting")`,
		`setState("connected")`,
		`if (hasConnectedOnce) setState("reconnecting")`,
		"setTimeout(connect, retryDelay / 2 + Math.random() * (retryDelay / 2))",
		"retryDelay = Math.min(retryDelay * 1.5, 4000)",
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("expected %q in /_gox/client.js", marker)
		}
	}
}

func TestWebSocketLiveEventAndJSEval(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "Init"}
	})

	ts := httptest.NewServer(app)
	defer ts.Close()

	// Perform raw RFC 6455 client handshake
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	keyBytes := make([]byte, 16)
	_, _ = rand.Read(keyBytes)
	wsKey := base64.StdEncoding.EncodeToString(keyBytes)

	fmt.Fprintf(conn, "GET /_gox/ws HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", wsKey)

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q (err=%v)", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}

	readServerMsg := func() serverMessage {
		t.Helper()
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(br, hdr); err != nil {
			t.Fatalf("read ws header: %v", err)
		}
		n := uint64(hdr[1] & 0x7F)
		if n == 126 {
			ext := make([]byte, 2)
			_, _ = io.ReadFull(br, ext)
			n = uint64(binary.BigEndian.Uint16(ext))
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(br, payload); err != nil {
			t.Fatalf("read ws payload: %v", err)
		}
		var msg serverMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			t.Fatalf("unmarshal server msg: %v", err)
		}
		return msg
	}

	sendClientMsg := func(msg clientMessage) {
		t.Helper()
		data, _ := json.Marshal(msg)
		mask := [4]byte{1, 2, 3, 4}
		var frame []byte
		frame = append(frame, 0x81) // FIN + text
		if len(data) < 126 {
			frame = append(frame, 0x80|byte(len(data)))
		} else {
			frame = append(frame, 0x80|126, byte(len(data)>>8), byte(len(data)))
		}
		frame = append(frame, mask[:]...)
		for i, b := range data {
			frame = append(frame, b^mask[i%4])
		}
		if _, err := conn.Write(frame); err != nil {
			t.Fatalf("write ws frame: %v", err)
		}
	}

	// 1. Initial patch
	msg := readServerMsg()
	if msg.Type != "patch" || !strings.Contains(msg.HTML, "Init:1") {
		t.Fatalf("unexpected initial patch: %+v", msg)
	}

	// 2. Dispatch `inc` event with bound `label`
	sendClientMsg(clientMessage{
		Type:  "event",
		ID:    "inc",
		Binds: map[string]string{"label": "Live"},
	})
	msg = readServerMsg()
	if msg.Type != "patch" || !strings.Contains(msg.HTML, "Live:2") {
		t.Fatalf("expected updated patch Live:2, got %+v", msg)
	}

	// 3. Dispatch `ask` event -> server sends js_eval -> client sends js_result -> server sends updated patch!
	sendClientMsg(clientMessage{Type: "event", ID: "ask"})
	evalMsg := readServerMsg()
	if evalMsg.Type != "js_eval" || evalMsg.ID == "" {
		t.Fatalf("expected js_eval from server, got %+v", evalMsg)
	}
	sendClientMsg(clientMessage{Type: "js_result", ID: evalMsg.ID, Value: "VexMaster"})
	patchMsg := readServerMsg()
	if patchMsg.Type != "patch" || !strings.Contains(patchMsg.HTML, "VexMaster:2") {
		t.Fatalf("expected patch VexMaster:2 after @js return, got %+v", patchMsg)
	}
}

type shrinkingHandlersComp struct {
	ctx   *goxrt.Context
	items int
}

func (c *shrinkingHandlersComp) Render(w io.Writer) error {
	c.ctx.RegisterHandler("shrink", func(_ []any) { c.items = 1 })
	for i := 1; i < c.items; i++ {
		c.ctx.RegisterHandler(fmt.Sprintf("item_%d", i), func(_ []any) {})
	}
	_, err := fmt.Fprintf(w, `<div>items:%d</div>`, c.items)
	return err
}

func dialTestWS(t *testing.T, tsURL string) (net.Conn, *bufio.Reader) {
	return dialTestWSPath(t, tsURL, "/_gox/ws")
}

func dialTestWSPath(t *testing.T, tsURL, wsPath string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(tsURL, "http://"))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	keyBytes := make([]byte, 16)
	_, _ = rand.Read(keyBytes)
	wsKey := base64.StdEncoding.EncodeToString(keyBytes)
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", wsPath, wsKey)

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q (err=%v)", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	return conn, br
}

func readTestWSMessage(t *testing.T, br *bufio.Reader) serverMessage {
	t.Helper()
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(br, hdr); err != nil {
		t.Fatalf("read ws header: %v", err)
	}
	n := uint64(hdr[1] & 0x7F)
	if n == 126 {
		ext := make([]byte, 2)
		_, _ = io.ReadFull(br, ext)
		n = uint64(binary.BigEndian.Uint16(ext))
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("read ws payload: %v", err)
	}
	var msg serverMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		t.Fatalf("unmarshal server msg: %v", err)
	}
	return msg
}

func sendTestWSMessage(t *testing.T, conn net.Conn, msg clientMessage) {
	t.Helper()
	data, _ := json.Marshal(msg)
	mask := [4]byte{1, 2, 3, 4}
	var frame []byte
	frame = append(frame, 0x81)
	if len(data) < 126 {
		frame = append(frame, 0x80|byte(len(data)))
	} else {
		frame = append(frame, 0x80|126, byte(len(data)>>8), byte(len(data)))
	}
	frame = append(frame, mask[:]...)
	for i, b := range data {
		frame = append(frame, b^mask[i%4])
	}
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write ws frame: %v", err)
	}
}

func TestWebSocketConcurrentRapidEventsNoRace(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "Init"}
	})
	ts := httptest.NewServer(app)
	defer ts.Close()

	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	initMsg := readTestWSMessage(t, br)
	if !strings.Contains(initMsg.HTML, "Init:1") {
		t.Fatalf("unexpected initial HTML: %s", initMsg.HTML)
	}

	const clicks = 25
	for i := 0; i < clicks; i++ {
		sendTestWSMessage(t, conn, clientMessage{Type: "event", ID: "inc"})
	}

	var lastHTML string
	for i := 0; i < clicks; i++ {
		msg := readTestWSMessage(t, br)
		lastHTML = msg.HTML
		if strings.Contains(lastHTML, "Init:26") {
			break
		}
	}
	if !strings.Contains(lastHTML, "Init:26") {
		t.Fatalf("expected final count Init:26 after %d rapid clicks, got %q", clicks, lastHTML)
	}

	// Verify shrinking dynamic handlers are pruned on re-render over WebSocket
	var sessCtxPtr atomic.Pointer[goxrt.Context]
	shrinkApp := New("Shrink", func(ctx *goxrt.Context) goxrt.Component {
		sessCtxPtr.Store(ctx)
		return &shrinkingHandlersComp{ctx: ctx, items: 5}
	})
	ts2 := httptest.NewServer(shrinkApp)
	defer ts2.Close()

	conn2, br2 := dialTestWS(t, ts2.URL)
	defer conn2.Close()
	_ = conn2.SetReadDeadline(time.Now().Add(5 * time.Second))

	first := readTestWSMessage(t, br2)
	if !strings.Contains(first.HTML, "items:5") {
		t.Fatalf("expected items:5, got %s", first.HTML)
	}
	if got := sessCtxPtr.Load().HandlerCount(); got != 5 {
		t.Fatalf("initial HandlerCount = %d, want 5", got)
	}

	sendTestWSMessage(t, conn2, clientMessage{Type: "event", ID: "shrink"})
	second := readTestWSMessage(t, br2)
	if !strings.Contains(second.HTML, "items:1") {
		t.Fatalf("expected items:1, got %s", second.HTML)
	}
	if got := sessCtxPtr.Load().HandlerCount(); got != 1 {
		t.Fatalf("after shrink HandlerCount = %d, want 1", got)
	}
}

func TestWebSocketReconnectRecoverPreservesBinds(t *testing.T) {
	app := New("Recover", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "Init"}
	})
	ts := httptest.NewServer(app)
	defer ts.Close()

	conn, br := dialTestWSPath(t, ts.URL, "/_gox/ws?recover=1")
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	sendTestWSMessage(t, conn, clientMessage{
		Type:  "recover",
		Binds: map[string]string{"label": "Draft Form"},
	})

	msg := readTestWSMessage(t, br)
	if msg.Type != "patch" || !strings.Contains(msg.HTML, "Draft Form:1") {
		t.Fatalf("expected first patch after recover to preserve Draft Form:1, got %+v", msg)
	}

	sendTestWSMessage(t, conn, clientMessage{
		Type:  "event",
		ID:    "inc",
		Binds: map[string]string{"label": "Draft Form"},
	})
	next := readTestWSMessage(t, br)
	if next.Type != "patch" || !strings.Contains(next.HTML, "Draft Form:2") {
		t.Fatalf("expected Draft Form:2 after event, got %+v", next)
	}
}

// hiddenBindTestComp renders its secret input (and registers that binder) only while show is
// true, the way Vex code for `@go(if show) { <input bind={secret} /> }` does.
type hiddenBindTestComp struct {
	ctx    *goxrt.Context
	show   bool
	secret string
	ticks  int
}

func (c *hiddenBindTestComp) Render(w io.Writer) error {
	c.ctx.RegisterBinder("show", func(v string) { c.show = v == "true" })
	c.ctx.RegisterHandler("tick", func(_ []any) { c.ticks++ })
	if _, err := io.WriteString(w, `<div><input type="checkbox" data-gox-bind="show" />`); err != nil {
		return err
	}
	if c.show {
		c.ctx.RegisterBinder("secret", func(v string) { c.secret = v })
		if _, err := fmt.Fprintf(w, `<input data-gox-bind="secret" value=%q />`, c.secret); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, `<p>show:%t|secret:%s|ticks:%d</p></div>`, c.show, c.secret, c.ticks)
	return err
}

func TestWebSocketRejectsBindsForHiddenInputs(t *testing.T) {
	app := New("HiddenBind", func(ctx *goxrt.Context) goxrt.Component {
		return &hiddenBindTestComp{ctx: ctx}
	})
	ts := httptest.NewServer(app)
	defer ts.Close()
	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	expect := func(step, want string) {
		t.Helper()
		if msg := readTestWSMessage(t, br); !strings.Contains(msg.HTML, want) {
			t.Fatalf("%s: expected %q, got %+v", step, want, msg)
		}
	}
	expect("initial render", "show:false|secret:|ticks:0")

	// Reveal the input, type into it, then hide it again.
	sendTestWSMessage(t, conn, clientMessage{Type: "bind", Seq: 1, Binds: map[string]string{"show": "true"}})
	expect("reveal", "show:true|secret:|ticks:0")
	sendTestWSMessage(t, conn, clientMessage{Type: "bind", Seq: 2, Binds: map[string]string{"secret": "typed"}})
	expect("type while visible", "show:true|secret:typed|ticks:0")
	sendTestWSMessage(t, conn, clientMessage{Type: "bind", Seq: 3, Binds: map[string]string{"show": "false"}})
	expect("hide", "show:false|secret:typed|ticks:0")

	// Crafted payloads for the hidden input must not mutate it. A rejected bind renders the same
	// HTML (no patch is sent), so each is followed by a tick event to observe the state.
	for i, msg := range []clientMessage{
		{Type: "bind", Seq: 4, Binds: map[string]string{"secret": "bind"}},
		{Type: "recover", Binds: map[string]string{"secret": "recover"}},
		{Type: "event", ID: "tick", Seq: 5, Binds: map[string]string{"secret": "event"}},
	} {
		sendTestWSMessage(t, conn, msg)
		if msg.Type != "event" {
			sendTestWSMessage(t, conn, clientMessage{Type: "event", ID: "tick"})
		}
		expect("crafted "+msg.Type, fmt.Sprintf("show:false|secret:typed|ticks:%d", i+1))
	}
}

func TestWebSocketReconnectRecoverRestoresRevealedBinds(t *testing.T) {
	app := New("HiddenBindRecover", func(ctx *goxrt.Context) goxrt.Component {
		return &hiddenBindTestComp{ctx: ctx}
	})
	ts := httptest.NewServer(app)
	defer ts.Close()

	// The recovered checkbox reveals the secret input, so its recovered value is applied too.
	conn, br := dialTestWSPath(t, ts.URL, "/_gox/ws?recover=1")
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	sendTestWSMessage(t, conn, clientMessage{
		Type:  "recover",
		Binds: map[string]string{"show": "true", "secret": "restored"},
	})
	if msg := readTestWSMessage(t, br); !strings.Contains(msg.HTML, "show:true|secret:restored|ticks:0") {
		t.Fatalf("expected revealed bind to be recovered, got %+v", msg)
	}

	// A recovered value for an input that stays hidden is dropped.
	conn2, br2 := dialTestWSPath(t, ts.URL, "/_gox/ws?recover=1")
	defer conn2.Close()
	_ = conn2.SetReadDeadline(time.Now().Add(5 * time.Second))
	sendTestWSMessage(t, conn2, clientMessage{
		Type:  "recover",
		Binds: map[string]string{"show": "false", "secret": "crafted"},
	})
	if msg := readTestWSMessage(t, br2); !strings.Contains(msg.HTML, "show:false|secret:|ticks:0") {
		t.Fatalf("expected hidden bind to be dropped on recover, got %+v", msg)
	}
}

func rawWSUpgradeRequest(t *testing.T, tsURL, origin string) (net.Conn, string) {
	t.Helper()
	host := strings.TrimPrefix(tsURL, "http://")
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	keyBytes := make([]byte, 16)
	_, _ = rand.Read(keyBytes)
	wsKey := base64.StdEncoding.EncodeToString(keyBytes)

	originHdr := ""
	if origin != "" {
		originHdr = "Origin: " + origin + "\r\n"
	}
	fmt.Fprintf(conn, "GET /_gox/ws HTTP/1.1\r\nHost: %s\r\n%sUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", host, originHdr, wsKey)

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		t.Fatalf("read status: %v", err)
	}
	return conn, statusLine
}

func TestWebSocketOriginCheckBlocksCSWSH(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "Init"}
	})
	ts := httptest.NewServer(app)
	defer ts.Close()

	// Cross-origin request must be rejected with 403 Forbidden
	c1, s1 := rawWSUpgradeRequest(t, ts.URL, "https://evil.example")
	c1.Close()
	if !strings.Contains(s1, "403") {
		t.Fatalf("expected 403 Forbidden for cross-origin WebSocket, got %q", s1)
	}

	// Non-HTTP(S) Origin must be rejected with 403 Forbidden
	c2, s2 := rawWSUpgradeRequest(t, ts.URL, "javascript:alert(1)")
	c2.Close()
	if !strings.Contains(s2, "403") {
		t.Fatalf("expected 403 Forbidden for invalid scheme Origin, got %q", s2)
	}

	// Same-origin request must succeed with 101 Switching Protocols
	c3, s3 := rawWSUpgradeRequest(t, ts.URL, ts.URL)
	c3.Close()
	if !strings.Contains(s3, "101") {
		t.Fatalf("expected 101 Switching Protocols for same-origin WebSocket, got %q", s3)
	}

	// Custom CheckOrigin hook allows explicitly trusted origin
	app.CheckOrigin = func(r *http.Request) bool {
		return r.Header.Get("Origin") == "https://trusted.example"
	}
	c4, s4 := rawWSUpgradeRequest(t, ts.URL, "https://trusted.example")
	c4.Close()
	if !strings.Contains(s4, "101") {
		t.Fatalf("expected 101 Switching Protocols for custom CheckOrigin, got %q", s4)
	}
}

type authTestKey struct{}

type authTestComp struct {
	user string
}

func (c *authTestComp) Render(w io.Writer) error {
	_, err := fmt.Fprintf(w, `<div>user:%s</div>`, c.user)
	return err
}

func TestAuthMiddlewareRequestContextPropagation(t *testing.T) {
	app := New("Auth", func(ctx *goxrt.Context) goxrt.Component {
		user, _ := ctx.ReqCtx.Value(authTestKey{}).(string)
		return &authTestComp{user: user}
	})

	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), authTestKey{}, "alice")
		app.ServeHTTP(w, r.WithContext(ctx))
	})

	// 1. SSR request sees authenticated user from ReqCtx
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "user:alice") {
		t.Fatalf("expected SSR HTML to render user:alice, got: %s", rec.Body.String())
	}

	// 2. WebSocket session also inherits ReqCtx from auth middleware
	ts := httptest.NewServer(wrapped)
	defer ts.Close()
	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	msg := readTestWSMessage(t, br)
	if !strings.Contains(msg.HTML, "user:alice") {
		t.Fatalf("expected WebSocket patch to render user:alice, got: %+v", msg)
	}
}

type staticTextComp struct {
	html string
}

func (c *staticTextComp) Render(w io.Writer) error {
	_, err := io.WriteString(w, c.html)
	return err
}

func TestRouterSSRStaticAndWSNavigation(t *testing.T) {
	tree := goxrouter.NewTree()
	var shellMounts atomic.Int32

	layout := goxrouter.LayoutEntry{
		Key: "Shell",
		Factory: func(ctx *goxrt.Context) goxrt.Component {
			id := shellMounts.Add(1)
			return routerLayoutTestComp{ctx: ctx, mountNum: int(id)}
		},
	}

	_ = tree.Add("/", func(_ *goxrt.Context, nav *goxrouter.Nav, _ goxrouter.Params) (goxrt.Component, bool) {
		return &staticTextComp{html: fmt.Sprintf("<p>home:%s</p>", nav.Path())}, true
	}, goxrouter.WithLayouts(layout))

	_ = tree.Add("/projects/{id}", func(_ *goxrt.Context, nav *goxrouter.Nav, p goxrouter.Params) (goxrt.Component, bool) {
		nav.SetTitle("Project " + p["id"])
		nav.Context().RegisterHandler("go_home", func(_ []any) {
			nav.Go("/")
		})
		return &staticTextComp{html: fmt.Sprintf(`<p>project:%s</p><button data-gox-on-click="go_home">Home</button>`, p["id"])}, true
	}, goxrouter.WithLayouts(layout))

	_ = tree.Redirect("/old", "/")
	tree.NotFound(func(_ *goxrt.Context, nav *goxrouter.Nav, _ goxrouter.Params) (goxrt.Component, bool) {
		nav.SetTitle("Not Found")
		return &staticTextComp{html: "<p>custom-404</p>"}, true
	}, layout)

	app := NewWithRouter("GoVex Studio", tree)
	app.Lang = "en"
	app.TitleTemplate = "%s | GoVex Studio"
	app.HeadHTML = `<link rel="icon" href="/favicon.svg" />`
	app.StaticFS = fstest.MapFS{
		"favicon.svg": &fstest.MapFile{Data: []byte(`<svg></svg>`)},
	}

	// 1. SSR static file serving
	recStatic := httptest.NewRecorder()
	app.ServeHTTP(recStatic, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))
	if recStatic.Code != http.StatusOK || !strings.Contains(recStatic.Body.String(), "<svg></svg>") {
		t.Fatalf("static asset /favicon.svg failed: status=%d body=%s", recStatic.Code, recStatic.Body.String())
	}

	// 2. SSR parameterized route with TitleTemplate, Lang, HeadHTML
	recProj := httptest.NewRecorder()
	app.ServeHTTP(recProj, httptest.NewRequest(http.MethodGet, "/projects/42", nil))
	if recProj.Code != http.StatusOK {
		t.Fatalf("GET /projects/42 status = %d, want 200", recProj.Code)
	}
	body := recProj.Body.String()
	for _, want := range []string{`<html lang="en">`, `<title>Project 42 | GoVex Studio</title>`, `<link rel="icon" href="/favicon.svg" />`, `project:42`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in SSR HTML, got:\n%s", want, body)
		}
	}

	// 3. SSR redirect & 404
	recRedir := httptest.NewRecorder()
	app.ServeHTTP(recRedir, httptest.NewRequest(http.MethodGet, "/old", nil))
	if recRedir.Code != http.StatusFound || recRedir.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 -> /, got status=%d loc=%q", recRedir.Code, recRedir.Header().Get("Location"))
	}

	rec404 := httptest.NewRecorder()
	app.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec404.Code != http.StatusNotFound || !strings.Contains(rec404.Body.String(), "custom-404") {
		t.Fatalf("expected 404 with custom-404, got status=%d body=%s", rec404.Code, rec404.Body.String())
	}

	// 4. Live WS SPA navigation preserves layout mount and supports programmatic nav.Go
	shellMounts.Store(0)
	ts := httptest.NewServer(app)
	defer ts.Close()
	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	initMsg := readTestWSMessage(t, br)
	if !strings.Contains(initMsg.HTML, "home:/") || !strings.Contains(initMsg.HTML, `shell="1"`) || initMsg.Nav {
		t.Fatalf("unexpected WS init patch: %+v", initMsg)
	}

	// Client-initiated navigate to /projects/alpha
	sendTestWSMessage(t, conn, clientMessage{Type: "navigate", Path: "/projects/alpha"})
	navMsg := readTestWSMessage(t, br)
	if !strings.Contains(navMsg.HTML, "project:alpha") || !strings.Contains(navMsg.HTML, `shell="1"`) || navMsg.Title != "Project alpha | GoVex Studio" || !navMsg.Nav {
		t.Fatalf("unexpected WS navigate patch: %+v", navMsg)
	}

	// Server-initiated programmatic nav.Go("/") resets document title to base title & sends url="/"
	sendTestWSMessage(t, conn, clientMessage{Type: "event", ID: "go_home", Binds: map[string]string{}})
	backMsg := readTestWSMessage(t, br)
	if !strings.Contains(backMsg.HTML, "home:/") || backMsg.URL != "/" || backMsg.Title != "GoVex Studio" || !backMsg.Nav {
		t.Fatalf("unexpected programmatic nav.Go patch: %+v", backMsg)
	}
}

func TestRouterSmoothPageTransitions(t *testing.T) {
	tree := goxrouter.NewTree()
	_ = tree.Add("/", func(ctx *goxrt.Context, nav *goxrouter.Nav, _ goxrouter.Params) (goxrt.Component, bool) {
		return &counterTestComp{ctx: ctx, count: 1, label: "Home"}, true
	})
	_ = tree.Add("/about", func(_ *goxrt.Context, nav *goxrouter.Nav, _ goxrouter.Params) (goxrt.Component, bool) {
		return &staticTextComp{html: "<p>about</p>"}, true
	})

	app := NewWithRouter("Transitions", tree)

	// 1. Default routed SSR ("none") omits View Transitions CSS and data-gox-transitions attribute
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if strings.Contains(rec.Body.String(), "::view-transition-old(root)") {
		t.Fatalf("did not expect View Transitions CSS when Transitions defaults to none")
	}
	if strings.Contains(rec.Body.String(), `data-gox-transitions=`) {
		t.Fatalf("did not expect data-gox-transitions when Transitions defaults to none")
	}

	// 2. Transitions = "fade" injects fade View Transitions CSS and data-gox-transitions="fade"
	app.Transitions = "fade"
	recFade := httptest.NewRecorder()
	app.ServeHTTP(recFade, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(recFade.Body.String(), "::view-transition-old(root)") || !strings.Contains(recFade.Body.String(), "gox-vt-fade-in") {
		t.Fatalf("expected fade View Transitions CSS when Transitions=\"fade\"")
	}
	if !strings.Contains(recFade.Body.String(), `data-gox-transitions="fade"`) {
		t.Fatalf("expected data-gox-transitions=\"fade\" when Transitions=\"fade\"")
	}

	// 3. Transitions = "slide" injects slide View Transitions CSS and data-gox-transitions="slide"
	app.Transitions = "slide"
	recSlide := httptest.NewRecorder()
	app.ServeHTTP(recSlide, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(recSlide.Body.String(), "gox-vt-slide-in") {
		t.Fatalf("expected slide View Transitions CSS when Transitions=\"slide\"")
	}
	if !strings.Contains(recSlide.Body.String(), `data-gox-transitions="slide"`) {
		t.Fatalf("expected data-gox-transitions=\"slide\" when Transitions=\"slide\"")
	}

	// 4. Transitions = "none" disables View Transitions CSS and data attribute
	app.Transitions = "none"
	recOff := httptest.NewRecorder()
	app.ServeHTTP(recOff, httptest.NewRequest(http.MethodGet, "/", nil))
	if strings.Contains(recOff.Body.String(), "::view-transition-old(root)") || strings.Contains(recOff.Body.String(), `data-gox-transitions=`) {
		t.Fatalf("did not expect View Transitions CSS or attribute when Transitions=\"none\"")
	}

	// 5. client.js ships startViewTransition + skipTransition + data-gox-transitions support
	recJS := httptest.NewRecorder()
	app.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil))
	if !strings.Contains(recJS.Body.String(), "startViewTransition") || !strings.Contains(recJS.Body.String(), "data-gox-transitions") {
		t.Fatalf("expected startViewTransition and data-gox-transitions in /_gox/client.js")
	}

	// 6. In-page state events do not set nav=true, route changes do
	ts := httptest.NewServer(app)
	defer ts.Close()
	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	initMsg := readTestWSMessage(t, br)
	if initMsg.Nav {
		t.Fatalf("expected initial patch nav=false, got true")
	}

	sendTestWSMessage(t, conn, clientMessage{Type: "event", ID: "inc", Binds: map[string]string{"label": "SameRoute"}})
	stateMsg := readTestWSMessage(t, br)
	if !strings.Contains(stateMsg.HTML, "SameRoute:2") || stateMsg.Nav {
		t.Fatalf("expected in-page update nav=false, got %+v", stateMsg)
	}

	sendTestWSMessage(t, conn, clientMessage{Type: "navigate", Path: "/about"})
	navMsg := readTestWSMessage(t, br)
	if !strings.Contains(navMsg.HTML, "<p>about</p>") || !navMsg.Nav {
		t.Fatalf("expected route transition nav=true, got %+v", navMsg)
	}
}

type routerLayoutTestComp struct {
	ctx      *goxrt.Context
	mountNum int
}

func (c routerLayoutTestComp) Render(w io.Writer) error {
	if _, err := fmt.Fprintf(w, `<div shell="%d">`, c.mountNum); err != nil {
		return err
	}
	if err := goxrouter.NewOutlet(c.ctx).Render(w); err != nil {
		return err
	}
	_, err := io.WriteString(w, "</div>")
	return err
}

func TestWebSocketReadTimeoutRefreshedByPong(t *testing.T) {
	writeMaskedFrame := func(conn net.Conn, opcode byte, payload []byte) error {
		mask := [4]byte{0x11, 0x22, 0x33, 0x44}
		frame := make([]byte, 0, 6+len(payload))
		frame = append(frame, 0x80|opcode, 0x80|byte(len(payload)))
		frame = append(frame, mask[:]...)
		for i, b := range payload {
			frame = append(frame, b^mask[i%4])
		}
		_, err := conn.Write(frame)
		return err
	}

	t.Run("pong keeps idle connection alive past single timeout window", func(t *testing.T) {
		srvConn, cliConn := net.Pipe()
		defer srvConn.Close()
		defer cliConn.Close()

		ws := &wsConn{conn: srvConn, br: bufio.NewReader(srvConn)}
		ws.SetReadTimeout(80 * time.Millisecond)

		errCh := make(chan error, 1)
		go func() {
			for i := 0; i < 2; i++ {
				time.Sleep(40 * time.Millisecond)
				if err := writeMaskedFrame(cliConn, 0xA, nil); err != nil {
					errCh <- err
					return
				}
			}
			time.Sleep(40 * time.Millisecond)
			errCh <- writeMaskedFrame(cliConn, 0x1, []byte("alive"))
		}()

		got, err := ws.ReadText()
		if err != nil {
			t.Fatalf("ReadText() failed despite Pong frames: %v", err)
		}
		if string(got) != "alive" {
			t.Fatalf("ReadText() = %q, want %q", string(got), "alive")
		}
		if writeErr := <-errCh; writeErr != nil {
			t.Fatalf("client writer failed: %v", writeErr)
		}
	})

	t.Run("silent peer still hits timeout", func(t *testing.T) {
		srvConn, cliConn := net.Pipe()
		defer srvConn.Close()
		defer cliConn.Close()

		ws := &wsConn{conn: srvConn, br: bufio.NewReader(srvConn)}
		ws.SetReadTimeout(40 * time.Millisecond)

		_, err := ws.ReadText()
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("expected net timeout error, got: %v", err)
		}
	})
}

func TestSecurityHeadersAndStyleEscaping(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "Sec"}
	})
	app.CSP = "default-src 'self'"
	app.Styles = "body{color:red;}</style><script>alert(1)</script><STYLE>"

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Errorf("Referrer-Policy = %q, want strict-origin-when-cross-origin", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'self'" {
		t.Errorf("Content-Security-Policy = %q", got)
	}
	body := rec.Body.String()
	if strings.Contains(strings.ToLower(body), "</style><script>") {
		t.Fatalf("unescaped </style> allowed script breakout: %s", body)
	}
	if !strings.Contains(body, `<\/style><script>`) {
		t.Fatalf("expected escaped <\\/style>, got: %s", body)
	}
}

func TestWebSocketMaxSessionsLimit(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "Cap"}
	})
	app.MaxSessions = 1

	ts := httptest.NewServer(app)
	defer ts.Close()

	conn, br := dialTestWS(t, ts.URL)
	_ = readTestWSMessage(t, br)
	if got := app.ActiveSessions(); got != 1 {
		conn.Close()
		t.Fatalf("ActiveSessions() = %d, want 1", got)
	}

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/_gox/ws", nil)
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		conn.Close()
		t.Fatalf("second WS status = %d, want 503", res.StatusCode)
	}

	conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for app.ActiveSessions() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := app.ActiveSessions(); got != 0 {
		t.Fatalf("ActiveSessions() after disconnect = %d, want 0", got)
	}
}

func TestWebSocketRejectsUnmaskedClientFrame(t *testing.T) {
	srvConn, cliConn := net.Pipe()
	defer srvConn.Close()
	defer cliConn.Close()

	ws := &wsConn{conn: srvConn, br: bufio.NewReader(srvConn)}
	go func() {
		buf := make([]byte, 16)
		_, _ = cliConn.Read(buf)
	}()
	go func() {
		_, _ = cliConn.Write([]byte{0x81, 0x02, 'h', 'i'})
	}()

	_, err := ws.ReadText()
	if err == nil || !strings.Contains(err.Error(), "unmasked") {
		t.Fatalf("expected unmasked client frame error, got: %v", err)
	}
}

type liveInputTestComp struct {
	ctx    *goxrt.Context
	search string
	cat    string
}

func (c *liveInputTestComp) Render(w io.Writer) error {
	c.ctx.RegisterBinder("search", func(v string) { c.search = v })
	evtID := c.ctx.NextEventID()
	c.ctx.RegisterHandler(evtID, func(args []any) {
		if len(args) > 0 {
			if s, ok := args[0].(string); ok {
				c.cat = s
			}
		}
	})
	_, err := fmt.Fprintf(w, `<div><input data-gox-bind="search" data-gox-live="150" value=%q /><select data-gox-on-change=%q value=%q></select><p>match:%s|cat:%s</p></div>`,
		c.search, evtID, c.cat, c.search, c.cat)
	return err
}

func TestLiveBindInputChangeAndCoalescing(t *testing.T) {
	app := New("LiveTest", func(ctx *goxrt.Context) goxrt.Component {
		return &liveInputTestComp{ctx: ctx}
	})

	// 1. client.js includes live input/change listeners and focused-element guard markers
	recJS := httptest.NewRecorder()
	app.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil))
	js := recJS.Body.String()
	for _, marker := range []string{
		"data-gox-live",
		"data-gox-on-input",
		"data-gox-on-change",
		"document.activeElement",
		"lastAck",
		"debounceTimers",
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("expected %q in /_gox/client.js", marker)
		}
	}

	ts := httptest.NewServer(app)
	defer ts.Close()
	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	initMsg := readTestWSMessage(t, br)
	if !strings.Contains(initMsg.HTML, "match:|cat:") {
		t.Fatalf("unexpected initial render: %+v", initMsg)
	}
	catEventID := "evt_1"

	// 2. Live "bind" message updates bound field immediately and echoes Ack
	sendTestWSMessage(t, conn, clientMessage{
		Type:  "bind",
		Seq:   1,
		Binds: map[string]string{"search": "aurora"},
	})
	bindMsg := readTestWSMessage(t, br)
	if bindMsg.Ack != 1 || !strings.Contains(bindMsg.HTML, "match:aurora|cat:") {
		t.Fatalf("unexpected live bind patch: %+v", bindMsg)
	}

	// 3. "event" with Value passes args[0] to onChange/onInput handler and echoes Ack
	sendTestWSMessage(t, conn, clientMessage{
		Type:  "event",
		ID:    catEventID,
		Seq:   2,
		Value: "backend",
		Binds: map[string]string{"search": "aurora"},
	})
	evtMsg := readTestWSMessage(t, br)
	if evtMsg.Ack != 2 || !strings.Contains(evtMsg.HTML, "match:aurora|cat:backend") {
		t.Fatalf("unexpected event Value patch: %+v", evtMsg)
	}

	// 4. Burst exceeding wsEventQueueSize (64) coalesces binds and preserves the final value + Ack
	const totalBurst = 90
	const finalSeq = uint64(10 + totalBurst - 1)
	for i := 0; i < totalBurst; i++ {
		seq := uint64(10 + i)
		sendTestWSMessage(t, conn, clientMessage{
			Type:  "bind",
			Seq:   seq,
			Binds: map[string]string{"search": fmt.Sprintf("q%d", i+1)},
		})
	}

	deadline := time.Now().Add(5 * time.Second)
	var latest serverMessage
	for time.Now().Before(deadline) {
		msg := readTestWSMessage(t, br)
		latest = msg
		if strings.Contains(msg.HTML, fmt.Sprintf("match:q%d|cat:backend", totalBurst)) && msg.Ack == finalSeq {
			return
		}
	}
	t.Fatalf("burst did not settle on final value q%d with ack %d; latest=%+v", totalBurst, finalSeq, latest)
}

type keyFocusTestComp struct {
	ctx     *goxrt.Context
	draft   string
	lastKey string
	focused bool
}

func (c *keyFocusTestComp) Render(w io.Writer) error {
	c.ctx.RegisterBinder("draft", func(v string) { c.draft = v })
	keyID := c.ctx.NextEventID()
	c.ctx.RegisterHandler(keyID, func(args []any) {
		c.lastKey = ""
		if len(args) > 0 {
			if s, ok := args[0].(string); ok {
				c.lastKey = s
			}
		}
	})
	focusID := c.ctx.NextEventID()
	c.ctx.RegisterHandler(focusID, func(_ []any) { c.focused = true })
	blurID := c.ctx.NextEventID()
	c.ctx.RegisterHandler(blurID, func(_ []any) { c.focused = false })
	_, err := fmt.Fprintf(w, `<div><input data-gox-bind="draft" value=%q data-gox-on-keydown=%q data-gox-on-focus=%q data-gox-on-blur=%q /><p>key:%s|draft:%s|focused:%t</p></div>`,
		c.draft, keyID, focusID, blurID, c.lastKey, c.draft, c.focused)
	return err
}

func TestKeyAndFocusEvents(t *testing.T) {
	app := New("KeyFocusTest", func(ctx *goxrt.Context) goxrt.Component {
		return &keyFocusTestComp{ctx: ctx}
	})

	// 1. client.js delegates key and focus events (focus/blur do not bubble, so focusin/focusout)
	recJS := httptest.NewRecorder()
	app.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil))
	js := recJS.Body.String()
	for _, marker := range []string{
		`delegateEvent("keydown", "keydown", true)`,
		`delegateEvent("keyup", "keyup", true)`,
		`delegateEvent("focusin", "focus", false)`,
		`delegateEvent("focusout", "blur", false)`,
		"if (withKey && e.isComposing) return;",
		"clearAllDebounces();",
		"payload.value = e.key",
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("expected %q in /_gox/client.js", marker)
		}
	}

	ts := httptest.NewServer(app)
	defer ts.Close()
	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	initMsg := readTestWSMessage(t, br)
	if !strings.Contains(initMsg.HTML, "key:|draft:|focused:false") {
		t.Fatalf("unexpected initial render: %+v", initMsg)
	}
	const keyEventID, focusEventID, blurEventID = "evt_1", "evt_2", "evt_3"

	// 2. focus event runs the onFocus handler
	sendTestWSMessage(t, conn, clientMessage{Type: "event", ID: focusEventID, Seq: 1})
	if msg := readTestWSMessage(t, br); msg.Ack != 1 || !strings.Contains(msg.HTML, "focused:true") {
		t.Fatalf("unexpected focus patch: %+v", msg)
	}

	// 3. keydown passes ev.key to the handler and applies buffered binds first
	sendTestWSMessage(t, conn, clientMessage{
		Type:  "event",
		ID:    keyEventID,
		Seq:   2,
		Value: "Enter",
		Binds: map[string]string{"draft": "ship it"},
	})
	if msg := readTestWSMessage(t, br); msg.Ack != 2 || !strings.Contains(msg.HTML, "key:Enter|draft:ship it|focused:true") {
		t.Fatalf("unexpected keydown patch: %+v", msg)
	}

	// 4. blur event runs the onBlur handler
	sendTestWSMessage(t, conn, clientMessage{Type: "event", ID: blurEventID, Seq: 3})
	if msg := readTestWSMessage(t, br); msg.Ack != 3 || !strings.Contains(msg.HTML, "focused:false") {
		t.Fatalf("unexpected blur patch: %+v", msg)
	}
}

type testCtxKey string

type statusWrapperWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWrapperWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWrapperWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func TestMiddlewareContextAndRouteGuards(t *testing.T) {
	const userKey testCtxKey = "user"

	tree := goxrouter.NewTree()
	_ = tree.Add("/", func(_ *goxrt.Context, _ *goxrouter.Nav, _ goxrouter.Params) (goxrt.Component, bool) {
		return &staticTextComp{html: "<p>home</p>"}, true
	})
	_ = tree.Add("/login", func(_ *goxrt.Context, _ *goxrouter.Nav, _ goxrouter.Params) (goxrt.Component, bool) {
		return &staticTextComp{html: "<p>login</p>"}, true
	})
	requireUser := func(ctx context.Context) (string, bool) {
		u, _ := ctx.Value(userKey).(string)
		if u == "" {
			return "/login", false
		}
		return "", true
	}
	_ = tree.Add("/dashboard", func(ctx *goxrt.Context, _ *goxrouter.Nav, _ goxrouter.Params) (goxrt.Component, bool) {
		u, _ := ctx.ReqCtx.Value(userKey).(string)
		return &staticTextComp{html: fmt.Sprintf("<p>dashboard:%s</p>", u)}, true
	}, goxrouter.WithGuards(requireUser))

	app := NewWithRouter("MW", tree)
	app.StaticFS = fstest.MapFS{
		"app.txt": &fstest.MapFile{Data: []byte("static-ok")},
	}

	var order []string
	var lastStatus atomic.Int32
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "mw1")
			sw := &statusWrapperWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r)
			lastStatus.Store(int32(sw.status))
		})
	})
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "mw2")
			w.Header().Set("X-Middleware", "applied")
			if u := r.Header.Get("X-User"); u != "" {
				r = r.WithContext(context.WithValue(r.Context(), userKey, u))
			}
			next.ServeHTTP(w, r)
		})
	})

	// 1. Static asset runs through middleware chain in registration order
	recStatic := httptest.NewRecorder()
	app.ServeHTTP(recStatic, httptest.NewRequest(http.MethodGet, "/app.txt", nil))
	if recStatic.Code != http.StatusOK || recStatic.Body.String() != "static-ok" || recStatic.Header().Get("X-Middleware") != "applied" {
		t.Fatalf("static with middleware failed: code=%d hdr=%q body=%q", recStatic.Code, recStatic.Header().Get("X-Middleware"), recStatic.Body.String())
	}
	if strings.Join(order, ",") != "mw1,mw2" {
		t.Fatalf("middleware execution order = %v, want [mw1 mw2]", order)
	}

	// 2. Guarded SSR route redirects when middleware did not populate user context
	recUnauth := httptest.NewRecorder()
	app.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
	if recUnauth.Code != http.StatusFound || recUnauth.Header().Get("Location") != "/login" {
		t.Fatalf("unauthenticated /dashboard: code=%d location=%q", recUnauth.Code, recUnauth.Header().Get("Location"))
	}
	if got := lastStatus.Load(); got != http.StatusFound {
		t.Fatalf("wrapped ResponseWriter status = %d, want 302", got)
	}

	// 3. Guarded SSR route succeeds when middleware populates r.Context()
	reqAuth := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	reqAuth.Header.Set("X-User", "alice")
	recAuth := httptest.NewRecorder()
	app.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK || !strings.Contains(recAuth.Body.String(), "<p>dashboard:alice</p>") {
		t.Fatalf("authenticated /dashboard: code=%d body=%s", recAuth.Code, recAuth.Body.String())
	}

	// 4. WebSocket route guard receives middleware context and Hijack works through ResponseWriter wrapper
	ts := httptest.NewServer(app)
	defer ts.Close()

	dialWithUser := func(wsPath, user string) (net.Conn, *bufio.Reader) {
		t.Helper()
		conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		keyBytes := make([]byte, 16)
		_, _ = rand.Read(keyBytes)
		wsKey := base64.StdEncoding.EncodeToString(keyBytes)
		extra := ""
		if user != "" {
			extra = fmt.Sprintf("X-User: %s\r\n", user)
		}
		fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n%s\r\n", wsPath, wsKey, extra)
		br := bufio.NewReader(conn)
		statusLine, err := br.ReadString('\n')
		if err != nil || !strings.Contains(statusLine, "101") {
			conn.Close()
			t.Fatalf("expected 101 Switching Protocols, got %q (err=%v)", statusLine, err)
		}
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				conn.Close()
				t.Fatalf("read header: %v", err)
			}
			if line == "\r\n" {
				break
			}
		}
		return conn, br
	}

	connUnauth, brUnauth := dialWithUser("/_gox/ws?path=/dashboard", "")
	defer connUnauth.Close()
	msgUnauth := readTestWSMessage(t, brUnauth)
	if !strings.Contains(msgUnauth.HTML, "<p>login</p>") || msgUnauth.URL != "/login" {
		t.Fatalf("expected unauthenticated WS guard redirect to /login, got %+v", msgUnauth)
	}

	connAuth, brAuth := dialWithUser("/_gox/ws?path=/dashboard", "alice")
	defer connAuth.Close()
	msgAuth := readTestWSMessage(t, brAuth)
	if !strings.Contains(msgAuth.HTML, "<p>dashboard:alice</p>") {
		t.Fatalf("expected authenticated WS dashboard:alice, got %+v", msgAuth)
	}
}

func TestCustomHandleAndHandleFunc(t *testing.T) {
	app := New("CustomHandlers", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 1, label: "GoVex"}
	})
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Wrapped", "1")
			next.ServeHTTP(w, r)
		})
	})
	app.Handle("/webhooks/ping", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	app.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "healthy")
	})

	// Custom Handle endpoint
	recHook := httptest.NewRecorder()
	app.ServeHTTP(recHook, httptest.NewRequest(http.MethodPost, "/webhooks/ping", nil))
	if recHook.Code != http.StatusOK || recHook.Body.String() != `{"ok":true}` || recHook.Header().Get("X-Wrapped") != "1" {
		t.Fatalf("custom Handle failed: code=%d hdr=%q body=%q", recHook.Code, recHook.Header().Get("X-Wrapped"), recHook.Body.String())
	}

	// Custom HandleFunc endpoint
	recHealth := httptest.NewRecorder()
	app.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recHealth.Code != http.StatusOK || recHealth.Body.String() != "healthy" || recHealth.Header().Get("X-Wrapped") != "1" {
		t.Fatalf("custom HandleFunc failed: code=%d hdr=%q body=%q", recHealth.Code, recHealth.Header().Get("X-Wrapped"), recHealth.Body.String())
	}

	// GoVex SSR and client.js routes continue serving cleanly
	recRoot := httptest.NewRecorder()
	app.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "<span>GoVex:1</span>") {
		t.Fatalf("SSR / failed alongside custom handlers: code=%d body=%s", recRoot.Code, recRoot.Body.String())
	}

	recJS := httptest.NewRecorder()
	app.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil))
	if recJS.Code != http.StatusOK || !strings.Contains(recJS.Body.String(), "morphRoot") {
		t.Fatalf("/_gox/client.js failed alongside custom handlers: code=%d", recJS.Code)
	}
}

func gunzipTestBody(t *testing.T, data []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	return out
}

func varyHasAcceptEncoding(h http.Header) bool {
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Accept-Encoding") {
				return true
			}
		}
	}
	return false
}

func TestClientJSETagAndGzip(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx}
	})
	get := func(method string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/_gox/client.js", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	plain := get(http.MethodGet, nil)
	etag := plain.Header().Get("ETag")
	if plain.Code != http.StatusOK || !bytes.Equal(plain.Body.Bytes(), clientJS) {
		t.Fatalf("plain client.js: status=%d len=%d", plain.Code, plain.Body.Len())
	}
	if len(etag) < 3 || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("expected a quoted strong ETag, got %q", etag)
	}
	if ce := plain.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("unexpected Content-Encoding %q without Accept-Encoding", ce)
	}
	if !varyHasAcceptEncoding(plain.Header()) {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", plain.Header().Values("Vary"))
	}
	if cc := plain.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", cc)
	}
	if again := get(http.MethodGet, nil).Header().Get("ETag"); again != etag {
		t.Fatalf("ETag not stable: %q vs %q", etag, again)
	}

	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		rec := get(http.MethodGet, map[string]string{"If-None-Match": inm})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("If-None-Match %q: status=%d len=%d, want 304 with empty body", inm, rec.Code, rec.Body.Len())
		}
		if rec.Header().Get("ETag") != etag {
			t.Fatalf("If-None-Match %q: 304 ETag = %q, want %q", inm, rec.Header().Get("ETag"), etag)
		}
	}
	for _, inm := range []string{`"other"`, `""`, strings.Trim(etag, `"`)} {
		if rec := get(http.MethodGet, map[string]string{"If-None-Match": inm}); rec.Code != http.StatusOK {
			t.Fatalf("If-None-Match %q: status=%d, want 200", inm, rec.Code)
		}
	}

	gz := get(http.MethodGet, map[string]string{"Accept-Encoding": "gzip"})
	gzTag := gz.Header().Get("ETag")
	if gz.Code != http.StatusOK || gz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip client.js: status=%d Content-Encoding=%q", gz.Code, gz.Header().Get("Content-Encoding"))
	}
	if gz.Body.Len() >= len(clientJS) {
		t.Fatalf("gzip body (%d bytes) not smaller than client.js (%d bytes)", gz.Body.Len(), len(clientJS))
	}
	if !bytes.Equal(gunzipTestBody(t, gz.Body.Bytes()), clientJS) {
		t.Fatalf("gunzipped client.js does not match the embedded file")
	}
	if !varyHasAcceptEncoding(gz.Header()) {
		t.Fatalf("expected Vary: Accept-Encoding on gzip response")
	}
	if gzTag == "" || gzTag == etag {
		t.Fatalf("gzip ETag %q must differ from identity ETag %q", gzTag, etag)
	}
	if rec := get(http.MethodGet, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": gzTag}); rec.Code != http.StatusNotModified {
		t.Fatalf("gzip If-None-Match: status=%d, want 304", rec.Code)
	}

	head := get(http.MethodHead, map[string]string{"Accept-Encoding": "gzip"})
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("ETag") != gzTag {
		t.Fatalf("HEAD client.js: status=%d len=%d etag=%q", head.Code, head.Body.Len(), head.Header().Get("ETag"))
	}

	for ae, want := range map[string]bool{
		"gzip":                true,
		"GZIP":                true,
		"x-gzip":              true,
		"deflate, gzip;q=0.5": true,
		"br , gzip ; q=1.0":   true,
		"*":                   true,
		"gzip;q=0":            false,
		"gzip;q=0.000":        false,
		"gzip;q=0, *":         false,
		"*;q=0":               false,
		"identity":            false,
		"br, deflate":         false,
		"gzipfoo":             false,
		"gzip;q=abc":          false,
		"gzip;q=NaN, *":       false,
		"gzip;q=Inf, *":       false,
		"":                    false,
	} {
		rec := get(http.MethodGet, map[string]string{"Accept-Encoding": ae})
		got := rec.Header().Get("Content-Encoding") == "gzip"
		if got != want {
			t.Fatalf("Accept-Encoding %q: gzip=%v, want %v", ae, got, want)
		}
		if !varyHasAcceptEncoding(rec.Header()) {
			t.Fatalf("Accept-Encoding %q: missing Vary: Accept-Encoding", ae)
		}
	}

	appMW := New("TestMW", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx}
	})
	appMW.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "br")
			next.ServeHTTP(w, r)
		})
	})
	mwReq := httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil)
	mwReq.Header.Set("Accept-Encoding", "gzip, br")
	mwRec := httptest.NewRecorder()
	appMW.ServeHTTP(mwRec, mwReq)
	if mwRec.Code != http.StatusOK || mwRec.Header().Get("Content-Encoding") != "br" || mwRec.Header().Get("ETag") != etag || !bytes.Equal(mwRec.Body.Bytes(), clientJS) {
		t.Fatalf("pre-encoded client.js: status=%d ce=%q etag=%q len=%d", mwRec.Code, mwRec.Header().Get("Content-Encoding"), mwRec.Header().Get("ETag"), mwRec.Body.Len())
	}
}

func TestSSRGzipAndUnaffectedRoutes(t *testing.T) {
	app := New("Test", func(ctx *goxrt.Context) goxrt.Component {
		return &counterTestComp{ctx: ctx, count: 7, label: "Zip"}
	})
	app.StaticFS = fstest.MapFS{
		"robots.txt": &fstest.MapFile{Data: []byte("User-agent: *\n")},
	}

	plainRec := httptest.NewRecorder()
	app.ServeHTTP(plainRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if plainRec.Header().Get("Content-Encoding") != "" || !strings.Contains(plainRec.Body.String(), "<span>Zip:7</span>") {
		t.Fatalf("plain SSR: Content-Encoding=%q body=%s", plainRec.Header().Get("Content-Encoding"), plainRec.Body.String())
	}
	if !varyHasAcceptEncoding(plainRec.Header()) {
		t.Fatalf("plain SSR: expected Vary: Accept-Encoding")
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	gzRec := httptest.NewRecorder()
	app.ServeHTTP(gzRec, req)
	if gzRec.Code != http.StatusOK || gzRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip SSR: status=%d Content-Encoding=%q", gzRec.Code, gzRec.Header().Get("Content-Encoding"))
	}
	if !varyHasAcceptEncoding(gzRec.Header()) || gzRec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("gzip SSR headers: %v", gzRec.Header())
	}
	if got := string(gunzipTestBody(t, gzRec.Body.Bytes())); got != plainRec.Body.String() {
		t.Fatalf("gunzipped SSR differs from plain SSR:\n%s\n---\n%s", got, plainRec.Body.String())
	}

	// Static files keep their existing (uncompressed) serving path.
	staticReq := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	staticReq.Header.Set("Accept-Encoding", "gzip")
	staticRec := httptest.NewRecorder()
	app.ServeHTTP(staticRec, staticReq)
	if staticRec.Code != http.StatusOK || staticRec.Header().Get("Content-Encoding") != "" || staticRec.Body.String() != "User-agent: *\n" {
		t.Fatalf("static file changed: status=%d Content-Encoding=%q body=%q", staticRec.Code, staticRec.Header().Get("Content-Encoding"), staticRec.Body.String())
	}

	// Real HTTP round trips: Go's transport asks for gzip and transparently decodes it.
	ts := httptest.NewServer(app)
	defer ts.Close()
	for _, p := range []string{"/", "/_gox/client.js"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !resp.Uncompressed {
			t.Fatalf("GET %s: status=%d uncompressed=%v", p, resp.StatusCode, resp.Uncompressed)
		}
		if p == "/" && !strings.Contains(string(body), "<span>Zip:7</span>") {
			t.Fatalf("GET / over HTTP: unexpected body %s", body)
		}
		if p == "/_gox/client.js" && !bytes.Equal(body, clientJS) {
			t.Fatalf("GET /_gox/client.js over HTTP: body mismatch")
		}
	}

	// WebSocket upgrade with Accept-Encoding: gzip still switches protocols uncompressed.
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /_gox/ws HTTP/1.1\r\nHost: %s\r\nAccept-Encoding: gzip\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", strings.TrimPrefix(ts.URL, "http://"))
	br := bufio.NewReader(conn)
	status, _ := br.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("WebSocket upgrade with Accept-Encoding: gzip: got %q", status)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-encoding:") {
			t.Fatalf("WebSocket upgrade must not set Content-Encoding: %q", line)
		}
	}
	msg := readTestWSMessage(t, br)
	if msg.Type == "" {
		t.Fatalf("expected a readable WebSocket frame after upgrade, got %+v", msg)
	}
}

type morphInvariantTestComp struct{ ctx *goxrt.Context }

func (c *morphInvariantTestComp) Render(w io.Writer) error {
	_, err := fmt.Fprint(w, `<div>morph</div>`)
	return err
}

// TestMorphingEdgeCaseInvariants locks the client-script contracts that the DOM
// morphing edge cases (#6) rely on: keyed list morphing, focus/selection
// restoration for replaced controls, and <option selected> sync for bound
// selects whose selection is rendered on the options instead of the select.
func TestMorphingEdgeCaseInvariants(t *testing.T) {
	app := New("MorphInvTest", func(ctx *goxrt.Context) goxrt.Component {
		return &morphInvariantTestComp{ctx: ctx}
	})

	recJS := httptest.NewRecorder()
	app.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/_gox/client.js", nil))
	if recJS.Code != http.StatusOK {
		t.Fatalf("/_gox/client.js: status=%d", recJS.Code)
	}
	js := recJS.Body.String()
	for _, marker := range []string{
		"morphRoot",
		// keyed morphing: list inserts/removals/reorders reuse live nodes
		"data-gox-key",
		"morphKeyedChildren",
		"insertBefore",
		// a replaced focused control regains focus plus its caret/selection
		"restoreFocus",
		// select sync honours <option selected> on bound selects
		"expectedSelectValue",
		// patch nodes are parsed via <template> so SVG children keep their
		// SVG namespace and case-correct attributes (viewBox, ...)
		"SVG namespace",
	} {
		if !strings.Contains(js, marker) {
			t.Fatalf("expected %q in /_gox/client.js", marker)
		}
	}
}

type keyedReorderTestComp struct {
	ctx     *goxrt.Context
	flipped bool
}

func (c *keyedReorderTestComp) Render(w io.Writer) error {
	flipID := c.ctx.NextEventID()
	c.ctx.RegisterHandler(flipID, func(_ []any) { c.flipped = !c.flipped })
	first, second := `<li data-gox-key="a">first</li>`, `<li data-gox-key="b">second</li>`
	if c.flipped {
		first, second = second, first
	}
	_, err := fmt.Fprintf(w, `<ul><button data-gox-on-click=%q>flip</button>%s%s</ul>`, flipID, first, second)
	return err
}

// TestKeyedPatchReorderEmitsKeysInOrder verifies the server side of keyed
// morphing: patches must carry data-gox-key through untouched and in the new
// order, so the client can move the live DOM nodes instead of recreating them.
func TestKeyedPatchReorderEmitsKeysInOrder(t *testing.T) {
	app := New("KeyedReorderTest", func(ctx *goxrt.Context) goxrt.Component {
		return &keyedReorderTestComp{ctx: ctx}
	})

	ts := httptest.NewServer(app)
	defer ts.Close()
	conn, br := dialTestWS(t, ts.URL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	init := readTestWSMessage(t, br)
	if !strings.Contains(init.HTML, `data-gox-key="a"`) || !strings.Contains(init.HTML, `data-gox-key="b"`) {
		t.Fatalf("expected data-gox-key attributes in the initial patch: %s", init.HTML)
	}
	if strings.Index(init.HTML, `data-gox-key="a"`) > strings.Index(init.HTML, `data-gox-key="b"`) {
		t.Fatalf("expected a before b in the initial patch: %s", init.HTML)
	}

	sendTestWSMessage(t, conn, clientMessage{Type: "event", ID: "evt_1", Seq: 1})
	flipped := readTestWSMessage(t, br)
	if strings.Index(flipped.HTML, `data-gox-key="a"`) < strings.Index(flipped.HTML, `data-gox-key="b"`) {
		t.Fatalf("expected b before a in the reorder patch: %s", flipped.HTML)
	}
}
