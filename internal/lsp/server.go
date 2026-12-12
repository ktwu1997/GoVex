package lsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/newoxanamerym/GoVex/internal/modfile"
)

// Server is a lightweight, zero-dependency GoVex Language Server (LSP over JSON-RPC 2.0 stdio).
type Server struct {
	in    *bufio.Reader
	out   io.Writer
	mu    sync.Mutex
	docs  map[string]string // URI -> latest document text
	gopls *goplsManager
}

// NewServer creates a new LSP server reading from in and writing to out.
func NewServer(in io.Reader, out io.Writer) *Server {
	return &Server{
		in:    bufio.NewReader(in),
		out:   out,
		docs:  make(map[string]string),
		gopls: newGoplsManager(),
	}
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
}

// Serve runs the main JSON-RPC message loop until EOF or exit.
func (s *Server) Serve() error {
	defer func() {
		if s.gopls != nil {
			s.gopls.CloseAll()
		}
	}()
	for {
		body, err := s.readMessage()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}

		var msg rpcMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}

		if shouldExit := s.handleMessage(msg); shouldExit {
			return nil
		}
	}
}

func (s *Server) handleMessage(msg rpcMessage) bool {
	switch msg.Method {
	case "initialize":
		s.sendResponse(msg.ID, map[string]any{
			"capabilities": map[string]any{
				"textDocumentSync": 1, // Full sync
				"completionProvider": map[string]any{
					"triggerCharacters": []string{"@", `"`, "{", "."},
				},
				"hoverProvider":      true,
				"definitionProvider": true,
				"codeActionProvider": true,
			},
			"serverInfo": map[string]any{
				"name":    "gox-lsp",
				"version": "0.2.0",
			},
		})

	case "shutdown":
		if s.gopls != nil {
			s.gopls.CloseAll()
		}
		s.sendResponse(msg.ID, nil)

	case "exit":
		if s.gopls != nil {
			s.gopls.CloseAll()
		}
		return true

	case "textDocument/didOpen":
		var p struct {
			TextDocument struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.docs[p.TextDocument.URI] = p.TextDocument.Text
			s.syncShadow(p.TextDocument.URI, p.TextDocument.Text)
			s.publishDiagnostics(p.TextDocument.URI, p.TextDocument.Text, true)
		}

	case "textDocument/didChange":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			ContentChanges []struct {
				Text string `json:"text"`
			} `json:"contentChanges"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && len(p.ContentChanges) > 0 {
			text := p.ContentChanges[len(p.ContentChanges)-1].Text
			s.docs[p.TextDocument.URI] = text
			s.syncShadow(p.TextDocument.URI, text)
			s.publishDiagnostics(p.TextDocument.URI, text, false)
		}

	case "textDocument/didSave":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			if text, ok := s.docs[p.TextDocument.URI]; ok {
				s.syncShadow(p.TextDocument.URI, text)
				s.publishDiagnostics(p.TextDocument.URI, text, true)
			}
		}

	case "textDocument/completion":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Position struct {
				Line      int `json:"line"`
				Character int `json:"character"`
			} `json:"position"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			items := s.complete(p.TextDocument.URI, p.Position.Line, p.Position.Character)
			s.sendResponse(msg.ID, map[string]any{
				"isIncomplete": false,
				"items":        items,
			})
		}

	case "textDocument/hover":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Position struct {
				Line      int `json:"line"`
				Character int `json:"character"`
			} `json:"position"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.sendResponse(msg.ID, s.hover(p.TextDocument.URI, p.Position.Line, p.Position.Character))
		}

	case "textDocument/definition":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Position struct {
				Line      int `json:"line"`
				Character int `json:"character"`
			} `json:"position"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.sendResponse(msg.ID, s.definition(p.TextDocument.URI, p.Position.Line, p.Position.Character))
		}

	case "textDocument/codeAction":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Context struct {
				Diagnostics []json.RawMessage `json:"diagnostics"`
				Only        []string          `json:"only"`
			} `json:"context"`
		}
		actions := []codeAction{}
		if json.Unmarshal(msg.Params, &p) == nil {
			actions = s.codeActions(p.TextDocument.URI, p.Context.Diagnostics, p.Context.Only)
		}
		s.sendResponse(msg.ID, actions)
	}
	return false
}

type lspDiagnostic struct {
	Range    lspRange `json:"range"`
	Severity int      `json:"severity"` // 1=Error, 2=Warning
	Code     string   `json:"code,omitempty"`
	Source   string   `json:"source"`
	Message  string   `json:"message"`
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

func (s *Server) syncShadow(uri, text string) (*goplsClient, string, shadowDoc) {
	filePath := uriToPath(uri)
	if s.gopls == nil || filePath == "" || !strings.HasSuffix(filePath, ".gox") || modfile.IsModFile(filepath.Base(filePath)) {
		return nil, "", shadowDoc{}
	}
	client, err := s.gopls.ClientFor(filePath)
	if err != nil {
		return nil, "", shadowDoc{}
	}
	shadowURI, doc, err := client.SyncShadow(filePath, uri, text)
	if err != nil {
		return nil, "", shadowDoc{}
	}
	return client, shadowURI, doc
}

// --- JSON-RPC 2.0 framing ---

func (s *Server) readMessage() ([]byte, error) {
	contentLen := -1
	for {
		line, err := s.in.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			val := strings.TrimSpace(line[len("content-length:"):])
			if n, err := strconv.Atoi(val); err == nil {
				contentLen = n
			}
		}
	}
	if contentLen < 0 {
		return nil, errors.New("lsp: missing Content-Length header")
	}
	body := make([]byte, contentLen)
	if _, err := io.ReadFull(s.in, body); err != nil {
		return nil, err
	}
	return body, nil
}

func (s *Server) sendResponse(id json.RawMessage, result any) {
	s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func (s *Server) sendNotification(method string, params any) {
	s.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (s *Server) writeJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.out, "Content-Length: %d\r\n\r\n%s", len(data), data)
}
