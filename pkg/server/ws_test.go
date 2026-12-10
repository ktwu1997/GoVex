package server

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// wsTestFrame is a frame written by the server side of a wsConn, as seen by a test client.
type wsTestFrame struct {
	fin     bool
	opcode  byte
	lenCode byte // 7-bit length field: the length itself, 126 (16-bit) or 127 (64-bit)
	payload []byte
}

// wsTestFrameHeader encodes a client frame header (masked when mask is non-nil).
func wsTestFrameHeader(fin bool, opcode byte, length uint64, mask []byte) []byte {
	b0 := opcode
	if fin {
		b0 |= 0x80
	}
	var maskBit byte
	if mask != nil {
		maskBit = 0x80
	}
	hdr := []byte{b0}
	switch {
	case length < 126:
		hdr = append(hdr, maskBit|byte(length))
	case length <= 0xFFFF:
		hdr = append(hdr, maskBit|126)
		hdr = binary.BigEndian.AppendUint16(hdr, uint16(length))
	default:
		hdr = append(hdr, maskBit|127)
		hdr = binary.BigEndian.AppendUint64(hdr, length)
	}
	return append(hdr, mask...)
}

// wsTestClientFrame encodes a complete masked client-to-server frame.
func wsTestClientFrame(fin bool, opcode byte, payload []byte) []byte {
	mask := []byte{0x37, 0xFA, 0x21, 0x3D}
	frame := wsTestFrameHeader(fin, opcode, uint64(len(payload)), mask)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	return frame
}

func readWSTestFrame(r io.Reader) (wsTestFrame, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return wsTestFrame{}, err
	}
	if hdr[1]&0x80 != 0 {
		return wsTestFrame{}, errors.New("server frame must not be masked")
	}
	f := wsTestFrame{fin: hdr[0]&0x80 != 0, opcode: hdr[0] & 0x0F, lenCode: hdr[1] & 0x7F}
	n := uint64(f.lenCode)
	switch f.lenCode {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return wsTestFrame{}, err
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return wsTestFrame{}, err
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	f.payload = make([]byte, n)
	_, err := io.ReadFull(r, f.payload)
	return f, err
}

// wsTestPeer connects a server-side wsConn to an in-memory client over net.Pipe.
// Frames the server writes are collected on frames.
type wsTestPeer struct {
	ws     *wsConn
	cli    net.Conn
	frames chan wsTestFrame
}

func newWSTestPeer(t *testing.T) *wsTestPeer {
	t.Helper()
	srvConn, cliConn := net.Pipe()
	t.Cleanup(func() {
		srvConn.Close()
		cliConn.Close()
	})
	p := &wsTestPeer{
		ws:     &wsConn{conn: srvConn, br: bufio.NewReader(srvConn)},
		cli:    cliConn,
		frames: make(chan wsTestFrame, 16),
	}
	go func() {
		defer close(p.frames)
		for {
			f, err := readWSTestFrame(cliConn)
			if err != nil {
				return
			}
			p.frames <- f
		}
	}()
	return p
}

// send writes raw bytes from the client in the background, since net.Pipe writes
// block until the server reads them.
func (p *wsTestPeer) send(chunks ...[]byte) {
	data := bytes.Join(chunks, nil)
	go func() { _, _ = p.cli.Write(data) }()
}

func (p *wsTestPeer) nextFrame(t *testing.T) wsTestFrame {
	t.Helper()
	select {
	case f, ok := <-p.frames:
		if !ok {
			t.Fatal("connection closed before the server wrote a frame")
		}
		return f
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a server frame")
	}
	return wsTestFrame{}
}

func (p *wsTestPeer) readText(t *testing.T) ([]byte, error) {
	t.Helper()
	type result struct {
		msg []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		msg, err := p.ws.ReadText()
		done <- result{msg, err}
	}()
	select {
	case r := <-done:
		return r.msg, r.err
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ReadText")
	}
	return nil, nil
}

func TestUpgradeWebSocketHandshake(t *testing.T) {
	upgraded := make(chan *wsConn, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgradeWebSocket(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		upgraded <- ws
	}))
	defer ts.Close()

	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// Sample key and expected accept value from RFC 6455 section 1.3.
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: localhost\r\nUpgrade: WebSocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read handshake response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", resp.StatusCode)
	}
	if got := resp.Header.Get("Upgrade"); !strings.EqualFold(got, "websocket") {
		t.Errorf("Upgrade = %q, want websocket", got)
	}
	if got := resp.Header.Get("Connection"); !strings.EqualFold(got, "Upgrade") {
		t.Errorf("Connection = %q, want Upgrade", got)
	}
	if got, want := resp.Header.Get("Sec-WebSocket-Accept"), "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="; got != want {
		t.Errorf("Sec-WebSocket-Accept = %q, want %q", got, want)
	}

	var ws *wsConn
	select {
	case ws = <-upgraded:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return a connection")
	}
	defer ws.Close()

	// The hijacked connection carries frames in both directions.
	if _, err := conn.Write(wsTestClientFrame(true, 0x1, []byte("hello"))); err != nil {
		t.Fatalf("write frame: %v", err)
	}
	msg, err := ws.ReadText()
	if err != nil || string(msg) != "hello" {
		t.Fatalf("ReadText() = %q, %v; want \"hello\", nil", msg, err)
	}
	if err := ws.WriteText([]byte("world")); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	f, err := readWSTestFrame(br)
	if err != nil {
		t.Fatalf("read server frame: %v", err)
	}
	if !f.fin || f.opcode != 0x1 || string(f.payload) != "world" {
		t.Fatalf("server frame = %+v, want final text frame \"world\"", f)
	}
}

func TestUpgradeWebSocketRejectsMalformedUpgrade(t *testing.T) {
	tests := []struct {
		name    string
		upgrade string
		key     string
		wantErr string
	}{
		{name: "missing Upgrade header", key: "dGhlIHNhbXBsZSBub25jZQ==", wantErr: "Upgrade"},
		{name: "wrong Upgrade protocol", upgrade: "h2c", key: "dGhlIHNhbXBsZSBub25jZQ==", wantErr: "Upgrade"},
		{name: "missing Sec-WebSocket-Key", upgrade: "websocket", wantErr: "Sec-WebSocket-Key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/ws", nil)
			if tt.upgrade != "" {
				r.Header.Set("Upgrade", tt.upgrade)
			}
			r.Header.Set("Connection", "Upgrade")
			if tt.key != "" {
				r.Header.Set("Sec-WebSocket-Key", tt.key)
			}
			r.Header.Set("Sec-WebSocket-Version", "13")

			ws, err := upgradeWebSocket(httptest.NewRecorder(), r)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("upgradeWebSocket() error = %v, want error mentioning %q", err, tt.wantErr)
			}
			if ws != nil {
				t.Fatal("upgradeWebSocket() returned a connection for a malformed upgrade")
			}
		})
	}

	t.Run("response writer without hijack support", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/ws", nil)
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		r.Header.Set("Sec-WebSocket-Version", "13")

		_, err := upgradeWebSocket(httptest.NewRecorder(), r)
		if err == nil || !strings.Contains(err.Error(), "hijacking") {
			t.Fatalf("upgradeWebSocket() error = %v, want hijacking error", err)
		}
	})
}

func TestWSReadTextSingleFrame(t *testing.T) {
	p := newWSTestPeer(t)
	p.send(wsTestClientFrame(true, 0x1, []byte("Hello")))

	msg, err := p.readText(t)
	if err != nil || string(msg) != "Hello" {
		t.Fatalf("ReadText() = %q, %v; want \"Hello\", nil", msg, err)
	}
}

func TestWSReadTextEmptyFrame(t *testing.T) {
	p := newWSTestPeer(t)
	p.send(wsTestClientFrame(true, 0x1, nil))

	msg, err := p.readText(t)
	if err != nil || len(msg) != 0 {
		t.Fatalf("ReadText() = %q, %v; want empty message, nil", msg, err)
	}
}

func TestWSReadTextUnmasksRFCExample(t *testing.T) {
	p := newWSTestPeer(t)
	// RFC 6455 section 5.7: a single-frame masked text message containing "Hello".
	p.send([]byte{0x81, 0x85, 0x37, 0xfa, 0x21, 0x3d, 0x7f, 0x9f, 0x4d, 0x51, 0x58})

	msg, err := p.readText(t)
	if err != nil || string(msg) != "Hello" {
		t.Fatalf("ReadText() = %q, %v; want \"Hello\", nil", msg, err)
	}
}

func TestWSReadTextFragmentedMessage(t *testing.T) {
	p := newWSTestPeer(t)
	p.send(
		wsTestClientFrame(false, 0x1, []byte("Hel")),
		wsTestClientFrame(false, 0x0, []byte("lo, ")),
		wsTestClientFrame(true, 0x0, []byte("world")),
	)

	msg, err := p.readText(t)
	if err != nil || string(msg) != "Hello, world" {
		t.Fatalf("ReadText() = %q, %v; want \"Hello, world\", nil", msg, err)
	}
}

func TestWSReadTextPingBetweenFragments(t *testing.T) {
	p := newWSTestPeer(t)
	// RFC 6455 section 5.4: control frames may be injected in the middle of a fragmented message.
	p.send(
		wsTestClientFrame(false, 0x1, []byte("frag")),
		wsTestClientFrame(true, 0x9, []byte("beat")),
		wsTestClientFrame(true, 0x0, []byte("mented")),
	)

	msg, err := p.readText(t)
	if err != nil || string(msg) != "fragmented" {
		t.Fatalf("ReadText() = %q, %v; want \"fragmented\", nil", msg, err)
	}
	f := p.nextFrame(t)
	if !f.fin || f.opcode != 0xA || string(f.payload) != "beat" {
		t.Fatalf("reply to ping = %+v, want final pong echoing \"beat\"", f)
	}
}

func TestWSReadTextExtendedPayloadLengths(t *testing.T) {
	for _, n := range []int{125, 126, 1000, 65535, 65536, 200 << 10, wsMaxFrameSize} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			payload := bytes.Repeat([]byte("abcdefghijklm"), n/13+1)[:n]
			p := newWSTestPeer(t)
			p.send(wsTestClientFrame(true, 0x1, payload))

			msg, err := p.readText(t)
			if err != nil {
				t.Fatalf("ReadText() error = %v", err)
			}
			if !bytes.Equal(msg, payload) {
				t.Fatalf("ReadText() returned %d bytes that differ from the %d bytes sent", len(msg), n)
			}
		})
	}
}

func TestWSWriteTextExtendedPayloadLengths(t *testing.T) {
	tests := []struct {
		n           int
		wantLenCode byte
	}{
		{0, 0},
		{125, 125},
		{126, 126},
		{65535, 126},
		{65536, 127},
		{wsMaxFrameSize + 1, 127},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.n), func(t *testing.T) {
			payload := bytes.Repeat([]byte{'x'}, tt.n)
			p := newWSTestPeer(t)
			errCh := make(chan error, 1)
			go func() { errCh <- p.ws.WriteText(payload) }()

			f := p.nextFrame(t)
			if err := <-errCh; err != nil {
				t.Fatalf("WriteText() error = %v", err)
			}
			if !f.fin || f.opcode != 0x1 {
				t.Fatalf("frame fin=%v opcode=%#x, want final text frame", f.fin, f.opcode)
			}
			if f.lenCode != tt.wantLenCode {
				t.Fatalf("7-bit length field = %d, want %d", f.lenCode, tt.wantLenCode)
			}
			if !bytes.Equal(f.payload, payload) {
				t.Fatalf("payload of %d bytes differs from the %d bytes written", len(f.payload), tt.n)
			}
		})
	}
}

func TestWSWritePing(t *testing.T) {
	p := newWSTestPeer(t)
	errCh := make(chan error, 1)
	go func() { errCh <- p.ws.WritePing() }()

	f := p.nextFrame(t)
	if err := <-errCh; err != nil {
		t.Fatalf("WritePing() error = %v", err)
	}
	if !f.fin || f.opcode != 0x9 || len(f.payload) != 0 {
		t.Fatalf("frame = %+v, want empty final ping", f)
	}
}

func TestWSReadTextPingRepliesWithPong(t *testing.T) {
	p := newWSTestPeer(t)
	p.send(
		wsTestClientFrame(true, 0x9, []byte("are you there")),
		wsTestClientFrame(true, 0x1, []byte("after ping")),
	)

	msg, err := p.readText(t)
	if err != nil || string(msg) != "after ping" {
		t.Fatalf("ReadText() = %q, %v; want \"after ping\", nil", msg, err)
	}
	f := p.nextFrame(t)
	if !f.fin || f.opcode != 0xA || string(f.payload) != "are you there" {
		t.Fatalf("reply to ping = %+v, want final pong echoing the ping payload", f)
	}
}

func TestWSReadTextIgnoresUnsolicitedPong(t *testing.T) {
	p := newWSTestPeer(t)
	p.send(
		wsTestClientFrame(true, 0xA, []byte("unsolicited")),
		wsTestClientFrame(true, 0x1, []byte("data")),
	)

	msg, err := p.readText(t)
	if err != nil || string(msg) != "data" {
		t.Fatalf("ReadText() = %q, %v; want \"data\", nil", msg, err)
	}
	select {
	case f := <-p.frames:
		t.Fatalf("server replied to a pong with %+v", f)
	default:
	}
}

func TestWSReadTextCloseFrame(t *testing.T) {
	p := newWSTestPeer(t)
	p.send(wsTestClientFrame(true, 0x8, []byte{0x03, 0xE8})) // 1000 normal closure

	msg, err := p.readText(t)
	if !errors.Is(err, io.EOF) || msg != nil {
		t.Fatalf("ReadText() = %q, %v; want nil, io.EOF", msg, err)
	}
	f := p.nextFrame(t)
	if !f.fin || f.opcode != 0x8 {
		t.Fatalf("reply to close = %+v, want final close frame", f)
	}
}

func TestWSReadTextUnmaskedFrameClosesWithProtocolError(t *testing.T) {
	p := newWSTestPeer(t)
	p.send([]byte{0x81, 0x02, 'h', 'i'})

	_, err := p.readText(t)
	if err == nil || !strings.Contains(err.Error(), "unmasked") {
		t.Fatalf("ReadText() error = %v, want unmasked client frame error", err)
	}
	f := p.nextFrame(t)
	if f.opcode != 0x8 || !bytes.Equal(f.payload, []byte{0x03, 0xEA}) {
		t.Fatalf("server frame = %+v, want close with status 1002 (protocol error)", f)
	}
}

func TestWSReadTextRejectsOversizedPayload(t *testing.T) {
	mask := []byte{1, 2, 3, 4}
	tests := []struct {
		name   string
		frames [][]byte
	}{
		{
			name:   "64-bit length one byte over the limit",
			frames: [][]byte{wsTestFrameHeader(true, 0x1, wsMaxFrameSize+1, mask)},
		},
		{
			name:   "64-bit length with the high bit set",
			frames: [][]byte{wsTestFrameHeader(true, 0x1, 1<<63, mask)},
		},
		{
			name:   "maximum 64-bit length",
			frames: [][]byte{wsTestFrameHeader(true, 0x1, ^uint64(0), mask)},
		},
		{
			name:   "oversized ping",
			frames: [][]byte{wsTestFrameHeader(true, 0x9, wsMaxFrameSize+1, mask)},
		},
		{
			name: "fragments that together exceed the limit",
			frames: [][]byte{
				wsTestClientFrame(false, 0x1, bytes.Repeat([]byte{'a'}, wsMaxFrameSize/2+1)),
				wsTestFrameHeader(true, 0x0, wsMaxFrameSize/2, mask),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newWSTestPeer(t)
			// Only the header of the oversized frame is sent: the server must reject it
			// before trying to read (or allocate) its payload.
			p.send(tt.frames...)

			msg, err := p.readText(t)
			if err == nil || !strings.Contains(err.Error(), "frame too large") {
				t.Fatalf("ReadText() = %d bytes, %v; want frame too large error", len(msg), err)
			}
		})
	}
}
