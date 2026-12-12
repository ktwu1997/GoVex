package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	goxrouter "github.com/newoxanamerym/GoVex/pkg/router"
	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

//go:embed client.js
var clientJS []byte

// clientJSETag, clientJSGzip and clientJSGzipETag are computed once so that
// /_gox/client.js revalidation and compression cost nothing per request.
var (
	clientJSETag     = clientJSHashETag("")
	clientJSGzip     = gzipBytes(clientJS)
	clientJSGzipETag = clientJSHashETag("-gzip")
)

func clientJSHashETag(suffix string) string {
	sum := sha256.Sum256(clientJS)
	return `"` + hex.EncodeToString(sum[:16]) + suffix + `"`
}

func gzipBytes(data []byte) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return buf.Bytes()
}

var gzipWriterPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

// acceptsGzip reports whether the request's Accept-Encoding allows a gzip response.
// An explicit gzip (or x-gzip) entry wins over "*"; a q-value of 0 or an
// unparsable q-value refuses the coding.
func acceptsGzip(r *http.Request) bool {
	gzipQ, starQ := -1.0, -1.0
	for _, line := range r.Header.Values("Accept-Encoding") {
		for _, item := range strings.Split(line, ",") {
			coding, params, _ := strings.Cut(item, ";")
			coding = strings.ToLower(strings.TrimSpace(coding))
			q := 1.0
			for _, param := range strings.Split(params, ";") {
				name, value, ok := strings.Cut(param, "=")
				if ok && strings.EqualFold(strings.TrimSpace(name), "q") {
					parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
					if err != nil || !(parsed >= 0 && parsed <= 1) {
						parsed = 0
					}
					q = parsed
				}
			}
			switch coding {
			case "gzip", "x-gzip":
				gzipQ = q
			case "*":
				starQ = q
			}
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// ComponentFactory creates a fresh component instance bound to a runtime Context.
type ComponentFactory func(ctx *goxrt.Context) goxrt.Component

// App serves a GoX application over HTTP (SSR) + WebSocket (live updates & @js bridge).
type App struct {
	Title          string
	TitleTemplate  string
	Lang           string
	HeadHTML       string
	Styles         string
	StaticDir      string
	StaticFS       fs.FS
	Factory        ComponentFactory
	Router         *goxrouter.Tree
	DevMode        bool
	Transitions    string                     // Page transition mode on SPA route changes: "none" (default), "fade", or "slide"
	CheckOrigin    func(r *http.Request) bool // Optional WebSocket Origin validator (defaults to strict same-origin)
	MaxSessions    int                        // Maximum concurrent WebSocket sessions (<= 0 means unlimited)
	CSP            string                     // Optional Content-Security-Policy response header
	activeSessions atomic.Int64
	mux            *http.ServeMux
	middlewares    []func(http.Handler) http.Handler
	handler        http.Handler
}

const (
	defaultMaxSessions    = 4096
	defaultBaseCSS        = "html,body{margin:0;padding:0}"
	fadeViewTransitionCSS = `::view-transition-old(root){animation:gox-vt-fade-out 150ms cubic-bezier(.4,0,1,1) both}
::view-transition-new(root){animation:gox-vt-fade-in 210ms cubic-bezier(.22,1,.36,1) both}
@keyframes gox-vt-fade-out{from{opacity:1}to{opacity:0}}
@keyframes gox-vt-fade-in{from{opacity:0}to{opacity:1}}
@media (prefers-reduced-motion:reduce){::view-transition-old(root),::view-transition-new(root){animation:none}}`
	slideViewTransitionCSS = `::view-transition-old(root){animation:gox-vt-slide-out 170ms cubic-bezier(.4,0,1,1) both}
::view-transition-new(root){animation:gox-vt-slide-in 240ms cubic-bezier(.22,1,.36,1) both}
@keyframes gox-vt-slide-out{from{opacity:1;transform:translateX(0)}to{opacity:0;transform:translateX(-14px)}}
@keyframes gox-vt-slide-in{from{opacity:0;transform:translateX(14px)}to{opacity:1;transform:translateX(0)}}
@media (prefers-reduced-motion:reduce){::view-transition-old(root),::view-transition-new(root){animation:none}}`
)

func normalizeTransitionMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "fade":
		return "fade"
	case "slide":
		return "slide"
	default:
		return "none"
	}
}

func viewTransitionCSS(mode string) string {
	switch mode {
	case "fade":
		return fadeViewTransitionCSS
	case "slide":
		return slideViewTransitionCSS
	default:
		return ""
	}
}

// New creates a new GoX HTTP/WebSocket server for the given root component factory.
func New(title string, factory ComponentFactory) *App {
	app := &App{
		Title:       title,
		Lang:        "en",
		Factory:     factory,
		DevMode:     os.Getenv("GOX_DEV") == "1",
		MaxSessions: defaultMaxSessions,
		mux:         http.NewServeMux(),
	}
	app.initRoutes()
	app.rebuildHandler()
	return app
}

// NewWithRouter creates a new GoX HTTP/WebSocket server backed by a radix-tree router.
func NewWithRouter(title string, tree *goxrouter.Tree) *App {
	app := &App{
		Title:       title,
		Lang:        "en",
		Router:      tree,
		DevMode:     os.Getenv("GOX_DEV") == "1",
		MaxSessions: defaultMaxSessions,
		mux:         http.NewServeMux(),
	}
	app.initRoutes()
	app.rebuildHandler()
	return app
}

func (a *App) initRoutes() {
	a.mux.HandleFunc("/", a.handleIndex)
	a.mux.HandleFunc("/_gox/client.js", a.handleClientJS)
	a.mux.HandleFunc("/_gox/ws", a.handleWS)
}

func (a *App) rebuildHandler() {
	var h http.Handler = a.mux
	for i := len(a.middlewares) - 1; i >= 0; i-- {
		h = a.middlewares[i](h)
	}
	a.handler = h
}

// Use appends standard Go HTTP middleware wrapping SSR, static, WebSocket, and custom handlers.
// Middleware executes in registration order (the first added runs outermost).
func (a *App) Use(mw ...func(http.Handler) http.Handler) {
	for _, m := range mw {
		if m != nil {
			a.middlewares = append(a.middlewares, m)
		}
	}
	a.rebuildHandler()
}

// Handle registers a custom HTTP handler for pattern on the underlying ServeMux.
func (a *App) Handle(pattern string, handler http.Handler) {
	a.mux.Handle(pattern, handler)
}

// HandleFunc registers a custom HTTP handler function for pattern on the underlying ServeMux.
func (a *App) HandleFunc(pattern string, fn http.HandlerFunc) {
	a.mux.HandleFunc(pattern, fn)
}

func (a *App) formatTitle(pageTitle string) string {
	if pageTitle != "" {
		if a.TitleTemplate != "" && strings.Contains(a.TitleTemplate, "%s") {
			return strings.ReplaceAll(a.TitleTemplate, "%s", pageTitle)
		}
		return pageTitle
	}
	return a.Title
}

func (a *App) docLang() string {
	if strings.TrimSpace(a.Lang) == "" {
		return "en"
	}
	return a.Lang
}

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.applySecurityHeaders(w)
	h := a.handler
	if h == nil {
		h = a.mux
	}
	h.ServeHTTP(w, r)
}

// ActiveSessions returns the number of currently active WebSocket tab sessions.
func (a *App) ActiveSessions() int64 {
	return a.activeSessions.Load()
}

func (a *App) applySecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	if h.Get("X-Content-Type-Options") == "" {
		h.Set("X-Content-Type-Options", "nosniff")
	}
	if h.Get("Referrer-Policy") == "" {
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	}
	if a.CSP != "" && h.Get("Content-Security-Policy") == "" {
		h.Set("Content-Security-Policy", a.CSP)
	}
}

func escapeStyleContent(css string) string {
	lower := strings.ToLower(css)
	idx := strings.Index(lower, "</style")
	if idx == -1 {
		return css
	}
	var b strings.Builder
	b.Grow(len(css) + 8)
	pos := 0
	for {
		b.WriteString(css[pos:idx])
		b.WriteString("<\\/style")
		pos = idx + len("</style")
		next := strings.Index(lower[pos:], "</style")
		if next == -1 {
			break
		}
		idx = pos + next
	}
	b.WriteString(css[pos:])
	return b.String()
}

// ListenAndServe starts the GoX HTTP/WebSocket server.
// If GOX_ADDR is set (e.g. by `govex dev`), it overrides addr.
func (a *App) ListenAndServe(addr string) error {
	if envAddr := os.Getenv("GOX_ADDR"); envAddr != "" {
		addr = envAddr
	}
	display := addr
	if strings.HasPrefix(addr, ":") {
		display = "localhost" + addr
	}
	log.Printf("GoVex server listening on http://%s", display)

	srv := &http.Server{
		Addr:              addr,
		Handler:           a,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		err := srv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return <-errCh
	}
}

func (a *App) handleClientJS(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "application/javascript; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Add("Vary", "Accept-Encoding")
	body, etag := clientJS, clientJSETag
	if acceptsGzip(r) && h.Get("Content-Encoding") == "" {
		h.Set("Content-Encoding", "gzip")
		body, etag = clientJSGzip, clientJSGzipETag
	}
	h.Set("ETag", etag)
	// ServeContent answers If-None-Match with 304 and handles HEAD and Range.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

func (a *App) tryServeStatic(w http.ResponseWriter, r *http.Request) bool {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || r.URL.Path == "/" {
		return false
	}
	if a.StaticFS == nil && a.StaticDir == "" {
		return false
	}
	cleaned := path.Clean("/" + r.URL.Path)
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" || rel == "." {
		return false
	}

	serveDisk := func() bool {
		if a.StaticDir == "" {
			return false
		}
		base := filepath.Clean(a.StaticDir)
		full := filepath.Join(base, filepath.FromSlash(rel))
		if full == base || strings.HasPrefix(full, base+string(filepath.Separator)) {
			if info, err := os.Stat(full); err == nil && info.Mode().IsRegular() {
				http.ServeFile(w, r, full)
				return true
			}
		}
		return false
	}

	if a.DevMode && serveDisk() {
		return true
	}
	if a.StaticFS != nil {
		if info, err := fs.Stat(a.StaticFS, rel); err == nil && !info.IsDir() {
			http.ServeFileFS(w, r, a.StaticFS, rel)
			return true
		}
	}
	return serveDisk()
}

func (a *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	if a.tryServeStatic(w, r) {
		return
	}

	ctx := goxrt.NewContext()
	ctx.ReqCtx = r.Context()
	ctx.SetLocation(r.URL.Path, r.URL.RawQuery)

	var comp goxrt.Component
	if a.Router != nil {
		match := a.Router.Match(r.URL.Path)
		if match.RedirectTo != "" {
			http.Redirect(w, r, match.RedirectTo, http.StatusFound)
			return
		}
		for _, g := range match.Guards {
			if redir, ok := g(r.Context()); !ok {
				if redir == "" {
					redir = "/"
				}
				http.Redirect(w, r, redir, http.StatusFound)
				return
			}
		}
		comp = a.Router.RootComponent(ctx)
	} else {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		comp = a.Factory(ctx)
	}

	ctx.BeginRender()
	var body bytes.Buffer
	err := comp.Render(&body)
	ctx.EndRender()
	if err != nil {
		http.Error(w, "render error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	dynCSS := ctx.CollectedCSS()
	docTitle := a.formatTitle(ctx.CurrentTitle())
	status := ctx.CurrentStatus()

	transitionMode := normalizeTransitionMode(a.Transitions)
	css := defaultBaseCSS
	if a.Router != nil {
		if vtCSS := viewTransitionCSS(transitionMode); vtCSS != "" {
			css += "\n" + vtCSS
		}
	}
	if a.Styles != "" {
		css += "\n" + a.Styles
	}
	if styled, ok := comp.(goxrt.StyledComponent); ok {
		if compCSS := styled.Styles(); compCSS != "" {
			if css != "" {
				css += "\n"
			}
			css += compCSS
		}
	}

	rootAttr := ""
	if a.DevMode {
		rootAttr += ` data-gox-dev="1"`
	}
	if a.Router != nil && (transitionMode == "fade" || transitionMode == "slide") {
		rootAttr += fmt.Sprintf(` data-gox-transitions=%q`, transitionMode)
	}
	// client.js keeps this current (connecting, connected, reconnecting); starting it in the
	// SSR markup lets CSS such as an offline banner key off it before any JS runs.
	rootAttr += ` data-gox-state="connecting"`

	extraHead := ""
	if strings.TrimSpace(a.HeadHTML) != "" {
		extraHead = "\n  " + strings.TrimSpace(a.HeadHTML)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Add("Vary", "Accept-Encoding")
	var out io.Writer = w
	if acceptsGzip(r) && w.Header().Get("Content-Encoding") == "" {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		zw := gzipWriterPool.Get().(*gzip.Writer)
		zw.Reset(w)
		defer func() {
			_ = zw.Close()
			zw.Reset(io.Discard)
			gzipWriterPool.Put(zw)
		}()
		out = zw
	}
	w.WriteHeader(status)
	fmt.Fprintf(out, `<!DOCTYPE html>
<html lang="%s">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>%s</title>%s
  <style>%s</style>
  <style id="gox-dynamic-styles">%s</style>
</head>
<body>
  <div id="gox-root"%s>%s</div>
  <script src="/_gox/client.js"></script>
</body>
</html>`, html.EscapeString(a.docLang()), html.EscapeString(docTitle), extraHead, escapeStyleContent(css), escapeStyleContent(dynCSS), rootAttr, body.String())
}

// Wire protocol messages
type clientMessage struct {
	Type  string            `json:"type"`
	ID    string            `json:"id"`
	Seq   uint64            `json:"seq,omitempty"`
	Path  string            `json:"path"`
	Binds map[string]string `json:"binds"`
	Value any               `json:"value"`
	Error string            `json:"error"`
}

type serverMessage struct {
	Type    string         `json:"type"`
	ID      string         `json:"id,omitempty"`
	Ack     uint64         `json:"ack,omitempty"`
	Target  string         `json:"target,omitempty"`
	HTML    string         `json:"html,omitempty"`
	CSS     *string        `json:"css,omitempty"`
	Title   string         `json:"title,omitempty"`
	URL     string         `json:"url,omitempty"`
	Replace bool           `json:"replace,omitempty"`
	Nav     bool           `json:"nav,omitempty"`
	Code    string         `json:"code,omitempty"`
	Vars    map[string]any `json:"vars,omitempty"`
}

type jsEvalResult struct {
	val any
	err error
}

// wsSession manages one live browser tab's WebSocket connection, component instance, and @js bridge.
type wsSession struct {
	app              *App
	ws               *wsConn
	ctx              context.Context
	cancel           context.CancelFunc
	rtCtx            *goxrt.Context
	comp             goxrt.Component
	events           chan clientMessage
	bindNotify       chan struct{}
	renderMu         sync.Mutex
	lastHTML         string
	lastCSS          string
	lastTitle        string
	lastPath         string
	navMu            sync.Mutex
	pendingURL       string
	pendingReplace   bool
	lastAckSeq       atomic.Uint64
	bindMu           sync.Mutex
	pendingBinds     map[string]string
	pendingBindSeq   uint64
	workerAppliedSeq uint64
	evalSeq          atomic.Uint64
	pendingMu        sync.Mutex
	pending          map[string]chan jsEvalResult
}

const (
	wsPingInterval   = 25 * time.Second
	wsReadTimeout    = 60 * time.Second
	wsEventQueueSize = 64
)

func (a *App) handleWS(w http.ResponseWriter, r *http.Request) {
	check := a.CheckOrigin
	if check == nil {
		check = checkSameOrigin
	}
	if !check(r) {
		http.Error(w, "websocket origin not allowed", http.StatusForbidden)
		return
	}

	for {
		cur := a.activeSessions.Load()
		if a.MaxSessions > 0 && cur >= int64(a.MaxSessions) {
			http.Error(w, "too many active sessions", http.StatusServiceUnavailable)
			return
		}
		if a.activeSessions.CompareAndSwap(cur, cur+1) {
			break
		}
	}

	ws, err := upgradeWebSocket(w, r)
	if err != nil {
		a.activeSessions.Add(-1)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer a.activeSessions.Add(-1)

	ctx, cancel := context.WithCancel(r.Context())
	sess := &wsSession{
		app:        a,
		ws:         ws,
		ctx:        ctx,
		cancel:     cancel,
		rtCtx:      goxrt.NewContext(),
		events:     make(chan clientMessage, wsEventQueueSize),
		bindNotify: make(chan struct{}, 1),
		pending:    make(map[string]chan jsEvalResult),
	}
	sess.rtCtx.ReqCtx = ctx
	sess.rtCtx.Bridge = sess

	initLoc := r.URL.Query().Get("path")
	initPath, initQuery := splitWSPath(initLoc)
	sess.rtCtx.SetLocation(initPath, initQuery)

	if a.Router != nil {
		sess.comp = a.Router.RootComponent(sess.rtCtx)
	} else {
		sess.comp = a.Factory(sess.rtCtx)
	}
	sess.rtCtx.OnNavigate = func(target string, replace bool) {
		p, q := splitWSPath(target)
		sess.rtCtx.SetLocation(p, q)
		sess.setPendingNavigate(target, replace)
	}
	sess.rtCtx.OnDirty = func() {
		sess.pushPatch()
	}

	defer func() {
		cancel()
		_ = ws.Close()
		sess.failAllPending(errors.New("websocket disconnected"))
	}()

	// Dedicated per-session event worker serializes state mutations without blocking the WS read loop for @js[T](...)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-sess.events:
				sess.handleEvent(ev)
			case <-sess.bindNotify:
				sess.flushPendingBinds()
			}
		}
	}()

	// Heartbeat goroutine: pings client periodically so dead tabs are reaped cleanly
	go func() {
		ticker := time.NewTicker(wsPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := ws.WritePing(); err != nil {
					cancel()
					_ = ws.Close()
					return
				}
			}
		}
	}()

	if r.URL.Query().Get("recover") == "1" {
		// Prime binders/handlers without pushing an initial patch that would overwrite half-filled DOM inputs
		sess.primeRender()
	} else {
		// Initial render to bind server-side handlers on this live session
		sess.pushPatch()
	}

	ws.SetReadTimeout(wsReadTimeout)
	for {
		raw, err := ws.ReadText()
		if err != nil {
			return
		}

		var msg clientMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}

		switch msg.Type {
		case "bind":
			select {
			case sess.events <- msg:
			default:
				// Coalesce latest bind updates when queue is full so live typing never stalls or drops final state
				sess.coalesceBind(msg)
			}

		case "event", "recover", "navigate":
			select {
			case sess.events <- msg:
			default:
				// Backpressure: drop excess events when the per-session queue is full
			}

		case "js_result":
			sess.resolvePending(msg.ID, msg.Value, msg.Error)
		}
	}
}

func (s *wsSession) recordAck(seq uint64) {
	if seq == 0 {
		return
	}
	for {
		cur := s.lastAckSeq.Load()
		if seq <= cur {
			return
		}
		if s.lastAckSeq.CompareAndSwap(cur, seq) {
			return
		}
	}
}

func (s *wsSession) coalesceBind(msg clientMessage) {
	s.bindMu.Lock()
	if s.pendingBinds == nil {
		s.pendingBinds = make(map[string]string, len(msg.Binds))
	}
	for k, v := range msg.Binds {
		s.pendingBinds[k] = v
	}
	if msg.Seq > s.pendingBindSeq {
		s.pendingBindSeq = msg.Seq
	}
	s.bindMu.Unlock()

	select {
	case s.bindNotify <- struct{}{}:
	default:
	}
}

func (s *wsSession) flushPendingBinds() {
	s.bindMu.Lock()
	binds := s.pendingBinds
	seq := s.pendingBindSeq
	s.pendingBinds = nil
	s.pendingBindSeq = 0
	s.bindMu.Unlock()

	if len(binds) == 0 && seq == 0 {
		return
	}
	s.renderMu.Lock()
	for k, v := range binds {
		s.rtCtx.SetBind(k, v)
	}
	s.renderMu.Unlock()

	if seq > s.workerAppliedSeq {
		s.workerAppliedSeq = seq
	}
	s.recordAck(seq)
	s.pushPatch()
}

func (s *wsSession) handleEvent(msg clientMessage) {
	if msg.Type == "navigate" {
		p, q := splitWSPath(msg.Path)
		s.rtCtx.SetLocation(p, q)
		s.recordAck(msg.Seq)
		s.pushPatch()
		return
	}
	if msg.Type == "bind" {
		if msg.Seq > 0 && msg.Seq <= s.workerAppliedSeq {
			return
		}
		s.renderMu.Lock()
		for k, v := range msg.Binds {
			s.rtCtx.SetBind(k, v)
		}
		s.renderMu.Unlock()
		if msg.Seq > s.workerAppliedSeq {
			s.workerAppliedSeq = msg.Seq
		}
		s.recordAck(msg.Seq)
		s.pushPatch()
		return
	}

	s.renderMu.Lock()
	unapplied := s.applyBinds(msg.Binds)
	s.renderMu.Unlock()

	if msg.Seq > s.workerAppliedSeq {
		s.workerAppliedSeq = msg.Seq
	}
	s.recordAck(msg.Seq)

	if msg.Type == "recover" {
		// Only inputs rendered in the latest pass accept binds. A recovered value can reveal another bound
		// input (e.g. a checkbox gating a field), so re-render and retry until no further bind applies.
		for len(unapplied) > 0 {
			s.primeRender()
			s.renderMu.Lock()
			next := s.applyBinds(unapplied)
			s.renderMu.Unlock()
			if len(next) == len(unapplied) {
				break
			}
			unapplied = next
		}
		s.pushPatch()
		return
	}
	var args []any
	if msg.Value != nil {
		args = []any{msg.Value}
	}
	s.rtCtx.Dispatch(msg.ID, args)
}

// applyBinds sets each bound field whose input was rendered in the latest pass and returns the binds
// that were rejected. Callers must hold renderMu.
func (s *wsSession) applyBinds(binds map[string]string) map[string]string {
	var rejected map[string]string
	for k, v := range binds {
		if !s.rtCtx.SetBind(k, v) {
			if rejected == nil {
				rejected = make(map[string]string)
			}
			rejected[k] = v
		}
	}
	return rejected
}

func (s *wsSession) setPendingNavigate(target string, replace bool) {
	s.navMu.Lock()
	s.pendingURL = target
	s.pendingReplace = replace
	s.navMu.Unlock()
}

func (s *wsSession) popPendingNavigate() (string, bool) {
	s.navMu.Lock()
	defer s.navMu.Unlock()
	u := s.pendingURL
	rep := s.pendingReplace
	s.pendingURL = ""
	s.pendingReplace = false
	return u, rep
}

func splitWSPath(raw string) (string, string) {
	if raw == "" {
		return "/", ""
	}
	pathPart, queryPart, hasQ := strings.Cut(raw, "?")
	if pathPart == "" {
		pathPart = "/"
	} else if !strings.HasPrefix(pathPart, "/") {
		pathPart = "/" + pathPart
	}
	if !hasQ {
		queryPart = ""
	}
	return pathPart, queryPart
}

func (s *wsSession) primeRender() {
	s.renderMu.Lock()
	defer s.renderMu.Unlock()

	s.rtCtx.BeginRender()
	err := s.comp.Render(io.Discard)
	s.rtCtx.EndRender()
	if err != nil {
		log.Printf("gox render error: %v", err)
	}
}

func (s *wsSession) pushPatch() {
	s.renderMu.Lock()
	defer s.renderMu.Unlock()

	s.rtCtx.BeginRender()
	var buf bytes.Buffer
	err := s.comp.Render(&buf)
	s.rtCtx.EndRender()
	if err != nil {
		log.Printf("gox render error: %v", err)
		return
	}

	nextHTML := buf.String()
	nextCSS := s.rtCtx.CollectedCSS()
	nextTitle := s.app.formatTitle(s.rtCtx.CurrentTitle())
	navURL, navReplace := s.popPendingNavigate()
	curPath := s.rtCtx.CurrentPath()
	isNav := s.lastPath != "" && (curPath != s.lastPath || navURL != "")
	s.lastPath = curPath

	if nextHTML == s.lastHTML && nextCSS == s.lastCSS && nextTitle == s.lastTitle && navURL == "" {
		return
	}
	s.lastHTML = nextHTML

	msg := serverMessage{
		Type: "patch",
		Ack:  s.lastAckSeq.Load(),
		HTML: nextHTML,
		Nav:  isNav,
	}
	if nextCSS != s.lastCSS {
		s.lastCSS = nextCSS
		msg.CSS = &nextCSS
	}
	if nextTitle != s.lastTitle {
		s.lastTitle = nextTitle
		if nextTitle != "" {
			msg.Title = nextTitle
		}
	}
	if navURL != "" {
		msg.URL = navURL
		msg.Replace = navReplace
	}

	s.sendJSON(msg)
}

func (s *wsSession) sendJSON(msg serverMessage) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if err := s.ws.WriteText(data); err != nil {
		s.cancel()
		_ = s.ws.Close()
	}
}

// ExecJS implements goxrt.JSBridge (fire-and-forget @js(...)).
func (s *wsSession) ExecJS(code string, vars map[string]any) {
	s.sendJSON(serverMessage{
		Type: "js_exec",
		Code: code,
		Vars: vars,
	})
}

// EvalJS implements goxrt.JSBridge (synchronous @js[T](...) waiting for browser reply).
func (s *wsSession) EvalJS(code string, vars map[string]any) (any, error) {
	id := fmt.Sprintf("js_%d", s.evalSeq.Add(1))
	ch := make(chan jsEvalResult, 1)

	s.pendingMu.Lock()
	s.pending[id] = ch
	s.pendingMu.Unlock()

	defer func() {
		s.pendingMu.Lock()
		delete(s.pending, id)
		s.pendingMu.Unlock()
	}()

	s.sendJSON(serverMessage{
		Type: "js_eval",
		ID:   id,
		Code: code,
		Vars: vars,
	})

	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()

	select {
	case res := <-ch:
		return res.val, res.err
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case <-timer.C:
		return nil, errors.New("gox: @js eval timed out")
	}
}

func (s *wsSession) resolvePending(id string, val any, errMsg string) {
	s.pendingMu.Lock()
	ch, ok := s.pending[id]
	s.pendingMu.Unlock()
	if !ok {
		return
	}
	var err error
	if errMsg != "" {
		err = errors.New(errMsg)
	}
	ch <- jsEvalResult{val: val, err: err}
}

func (s *wsSession) failAllPending(err error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	for id, ch := range s.pending {
		select {
		case ch <- jsEvalResult{err: err}:
		default:
		}
		delete(s.pending, id)
	}
}
