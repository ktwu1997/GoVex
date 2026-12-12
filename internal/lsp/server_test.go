package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/newoxanamerym/GoVex/internal/diag"
)

func TestValidateDocumentDiagnostics(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "core", "components"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map {
    ui -> "./core/components/"
}`), 0o644)

	// Invalid alias typo in App.gox -> should emit E001
	diags := ValidateDocument(filepath.Join(dir, "core", "App.gox"), `mod app
from "uii" use { Header }
export component App() { return <div /> }
`)
	if !diags.ContainsCode("E001") {
		t.Fatalf("expected E001 diagnostic, got: %+v", diags)
	}

	// Reserved key in _mod.gox -> should emit E010
	modDiags := ValidateDocument(filepath.Join(dir, "_mod.gox"), `map { styles -> "./s/" }`)
	if !modDiags.ContainsCode("E010") {
		t.Fatalf("expected E010 diagnostic for _mod.gox, got: %+v", modDiags)
	}
}

func TestLSPStdioInitializeAndCompletion(t *testing.T) {
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "core", "components")
	_ = os.MkdirAll(uiDir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map { ui -> "./core/components/" }`), 0o644)
	_ = os.WriteFile(filepath.Join(uiDir, "Header.gox"), []byte(`mod ui
export component Header() { return <h1 /> }
`), 0o644)

	appURI := pathToFileURI(filepath.Join(dir, "core", "App.gox"))

	var inBuf bytes.Buffer
	writeRPC := func(msg map[string]any) {
		b, _ := json.Marshal(msg)
		fmt.Fprintf(&inBuf, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}

	writeRPC(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/didOpen",
		"params": map[string]any{
			"textDocument": map[string]any{
				"uri":  appURI,
				"text": "mod app\nfrom \"ui\" use { \nexport component App() { return <div /> }",
			},
		},
	})
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "textDocument/completion",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": appURI},
			"position":     map[string]any{"line": 1, "character": 16},
		},
	})
	writeRPC(map[string]any{"jsonrpc": "2.0", "method": "exit"})

	var outBuf bytes.Buffer
	srv := NewServer(&inBuf, &outBuf)
	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve error: %v", err)
	}

	out := outBuf.String()
	if !strings.Contains(out, `"gox-lsp"`) {
		t.Errorf("expected initialize response with gox-lsp, got:\n%s", out)
	}
	if !strings.Contains(out, `"Header"`) {
		t.Errorf("expected completion item 'Header' from ui module, got:\n%s", out)
	}
}

func TestGoTypecheckErrorMapping(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	_ = os.MkdirAll(coreDir, 0o755)

	src := `mod App

import("fmt")

export component App() {
    msg := error.Sprintf("Hello %s", "GoX")
    return (
        <div><h1>{msg}</h1></div>
    )
}
`
	appPath := filepath.Join(coreDir, "App.gox")
	_ = os.WriteFile(appPath, []byte(src), 0o644)

	diags := typecheckGoInProject(appPath, src)
	if len(diags) == 0 {
		t.Fatalf("expected Go compiler diagnostics for error.Sprintf, got none")
	}

	foundSprintf := false
	for _, d := range diags {
		if strings.Contains(d.Message, "Sprintf") && d.Line == 6 {
			foundSprintf = true
		}
	}
	if !foundSprintf {
		t.Errorf("expected error.Sprintf diagnostic mapped to line 6, got: %+v", diags)
	}
}

func TestBuildShadowGo(t *testing.T) {
	goxSrc := `mod App

from "css" use "app.css"

import (
    "fmt"
    "gox/pkg/styles"
)

@style(
    body { color: red; }
)

export component App() {
    state count = 0
    msg := fmt.Sprintf("hi %d", count)
    next := @js[string](window.prompt("name", $msg))
    return (
        <div>
            <h1>{next}</h1>
        </div>
    )
}`
	doc := buildShadowGo(goxSrc)
	origLines := strings.Split(goxSrc, "\n")
	shadowLines := strings.Split(doc.Code, "\n")
	if len(origLines) != len(shadowLines) {
		t.Fatalf("line count mismatch: orig=%d shadow=%d\n%s", len(origLines), len(shadowLines), doc.Code)
	}
	if doc.Module != "App" {
		t.Errorf("Module = %q, want App", doc.Module)
	}
	if !strings.Contains(doc.Code, `"github.com/newoxanamerym/GoVex/pkg/styles"`) {
		t.Errorf("expected rewritten gox/pkg/styles import in shadow:\n%s", doc.Code)
	}
	if !strings.Contains(doc.Code, "count := 0") {
		t.Errorf("expected state rewritten to `count := 0` in shadow:\n%s", doc.Code)
	}
	if !strings.Contains(doc.Code, "(*new(string))") {
		t.Errorf("expected @js[string] rewritten to (*new(string)) in shadow:\n%s", doc.Code)
	}
}

func TestGoplsProxyCompletionAndHover(t *testing.T) {
	if findGopls() == "" {
		t.Skip("gopls binary not installed")
	}

	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	_ = os.MkdirAll(coreDir, 0o755)

	appSrc := `mod App

import (
    "fmt"
    "gox/styles"
)

export component App() {
    msg := fmt.
    st := styles.Style{
        Bg: styles.Colors.
    }
    return (
        <div style={st}><h1>{msg}</h1></div>
    )
}
`
	appPath := filepath.Join(coreDir, "App.gox")
	_ = os.WriteFile(appPath, []byte(appSrc), 0o644)
	appURI := pathToFileURI(appPath)

	pr, pw := io.Pipe()
	var outBuf bytes.Buffer
	outDone := make(chan struct{})

	// Read responses concurrently using another pipe
	rr, rw := io.Pipe()
	srv := NewServer(pr, rw)
	go func() {
		_ = srv.Serve()
		_ = rw.Close()
	}()

	writeRPC := func(msg map[string]any) {
		b, _ := json.Marshal(msg)
		_, _ = fmt.Fprintf(pw, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}

	respCh := make(chan map[string]any, 16)
	go func() {
		br := bufio.NewReader(rr)
		for {
			frame, err := readLSPFrame(br)
			if err != nil {
				close(outDone)
				return
			}
			var m map[string]any
			if json.Unmarshal(frame, &m) == nil && m["id"] != nil {
				respCh <- m
			}
			outBuf.Write(frame)
		}
	}()

	waitResp := func(wantID float64) map[string]any {
		t.Helper()
		for m := range respCh {
			if id, ok := m["id"].(float64); ok && id == wantID {
				return m
			}
		}
		t.Fatalf("did not receive response id=%.0f", wantID)
		return nil
	}

	writeRPC(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	waitResp(1)

	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/didOpen",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": appURI, "text": appSrc},
		},
	})

	// 1. Completion after `fmt.` (line 8, char 15: `    msg := fmt.`)
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "textDocument/completion",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": appURI},
			"position":     map[string]any{"line": 8, "character": 15},
		},
	})
	comp1, _ := json.Marshal(waitResp(2))
	if !strings.Contains(string(comp1), `"Sprintf"`) {
		t.Errorf("expected `Sprintf` completion from gopls after `fmt.`, got:\n%s", string(comp1))
	}

	// 2. Send didChange fixing line 8 so Go parser reaches lines 9-10 cleanly, then test `styles.Colors.` and Hover
	appSrc2 := strings.Replace(appSrc, "msg := fmt.", `msg := fmt.Sprintf("hi")`, 1)
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/didChange",
		"params": map[string]any{
			"textDocument":   map[string]any{"uri": appURI},
			"contentChanges": []map[string]any{{"text": appSrc2}},
		},
	})

	// Completion after `styles.Colors.` (line 10, char 26: `        Bg: styles.Colors.`)
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "textDocument/completion",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": appURI},
			"position":     map[string]any{"line": 10, "character": 26},
		},
	})
	comp2, _ := json.Marshal(waitResp(3))
	if !strings.Contains(string(comp2), `"Red600"`) {
		t.Errorf("expected `Red600` completion from gopls after `styles.Colors.`, got:\n%s", string(comp2))
	}

	// 3. Hover on `styles.Style` (line 9, char 19)
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "textDocument/hover",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": appURI},
			"position":     map[string]any{"line": 9, "character": 19},
		},
	})
	hoverResp, _ := json.Marshal(waitResp(4))
	if !strings.Contains(string(hoverResp), "Style") {
		t.Errorf("expected hover info for `styles.Style` from gopls, got:\n%s", string(hoverResp))
	}

	writeRPC(map[string]any{"jsonrpc": "2.0", "method": "exit"})
	_ = pw.Close()
	<-outDone
}

func TestFromNonexistWithoutModFileProducesE001(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	_ = os.MkdirAll(coreDir, 0o755)

	src := `mod App
from "nonexist" use { NonexistComponent }
export component App() {
    return <div></div>
}
`
	diags := ValidateDocument(filepath.Join(coreDir, "App.gox"), src)
	if !diags.ContainsCode("E001") {
		t.Fatalf("expected E001 when _mod.gox is missing for from-import, got: %+v", diags)
	}
}

func TestShadowExactColumnAndMultilineJS(t *testing.T) {
	src := `mod App
import ("fmt")
export component App() {
    state jsText string = "init"
    mainStyle := "red"
    @js(
        console.log($jsText)
    )
    return (
        <div style={mainStyle} class="main">
            <h1>{jsText}</h1>
        </div>
    )
}`
	doc := buildShadowGo(src)
	origLines := strings.Split(src, "\n")
	shadowLines := strings.Split(doc.Code, "\n")
	if len(origLines) != len(shadowLines) {
		t.Fatalf("line count mismatch: orig=%d shadow=%d", len(origLines), len(shadowLines))
	}

	// Verify multi-line @js(...) body lines are commented out
	if !strings.HasPrefix(shadowLines[6], "//") {
		t.Errorf("expected line 6 inside multi-line @js(...) to be commented out, got %q", shadowLines[6])
	}

	// Verify exact column alignment for `{mainStyle}` on line 9 and `{jsText}` on line 10
	origStyleCol := strings.Index(origLines[9], "mainStyle")
	shadowStyleCol := strings.Index(shadowLines[9], "mainStyle")
	if origStyleCol != shadowStyleCol {
		t.Errorf("mainStyle col mismatch: orig=%d shadow=%d (%q)", origStyleCol, shadowStyleCol, shadowLines[9])
	}

	origJsCol := strings.Index(origLines[10], "jsText")
	shadowJsCol := strings.Index(shadowLines[10], "jsText")
	if origJsCol != shadowJsCol {
		t.Errorf("jsText col mismatch: orig=%d shadow=%d (%q)", origJsCol, shadowJsCol, shadowLines[10])
	}
}

func TestGoplsHoverAndDefinitionInHTMLInterpolation(t *testing.T) {
	if findGopls() == "" {
		t.Skip("gopls binary not installed")
	}

	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	_ = os.MkdirAll(coreDir, 0o755)

	appSrc := `mod App

import (
    "fmt"
    "gox/styles"
)

export component App() {
    state jsText string = "init"
    msg := fmt.Sprintf("hi %s", jsText)
    mainStyle := styles.Style{
        Bg: styles.Colors.Red600,
    }
    @js(
        console.log($jsText)
    )
    return (
        <div style={mainStyle} class="main">
            <h1>{msg}</h1>
        </div>
    )
}
`
	appPath := filepath.Join(coreDir, "App.gox")
	_ = os.WriteFile(appPath, []byte(appSrc), 0o644)
	appURI := pathToFileURI(appPath)

	pr, pw := io.Pipe()
	rr, rw := io.Pipe()
	srv := NewServer(pr, rw)
	go func() {
		_ = srv.Serve()
		_ = rw.Close()
	}()

	writeRPC := func(msg map[string]any) {
		b, _ := json.Marshal(msg)
		_, _ = fmt.Fprintf(pw, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}

	respCh := make(chan map[string]any, 16)
	outDone := make(chan struct{})
	go func() {
		br := bufio.NewReader(rr)
		for {
			frame, err := readLSPFrame(br)
			if err != nil {
				close(outDone)
				return
			}
			var m map[string]any
			if json.Unmarshal(frame, &m) == nil && m["id"] != nil {
				respCh <- m
			}
		}
	}()

	waitResp := func(wantID float64) map[string]any {
		t.Helper()
		for m := range respCh {
			if id, ok := m["id"].(float64); ok && id == wantID {
				return m
			}
		}
		t.Fatalf("did not receive response id=%.0f", wantID)
		return nil
	}

	writeRPC(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	waitResp(1)
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"method":  "textDocument/didOpen",
		"params":  map[string]any{"textDocument": map[string]any{"uri": appURI, "text": appSrc}},
	})

	// Line 17: `        <div style={mainStyle} class="main">` -> mainStyle at char 22
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "textDocument/hover",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": appURI},
			"position":     map[string]any{"line": 17, "character": 22},
		},
	})
	hoverRes, _ := json.Marshal(waitResp(2))
	if !strings.Contains(string(hoverRes), "styles.Style") {
		t.Errorf("expected hover on {mainStyle} in HTML to contain styles.Style, got:\n%s", string(hoverRes))
	}

	// Definition on {mainStyle} at line 17, char 22 -> should jump back to line 10 in App.gox
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "textDocument/definition",
		"params": map[string]any{
			"textDocument": map[string]any{"uri": appURI},
			"position":     map[string]any{"line": 17, "character": 22},
		},
	})
	defRes, _ := json.Marshal(waitResp(3))
	if !strings.Contains(string(defRes), appURI) || !strings.Contains(string(defRes), `"line":10`) {
		t.Errorf("expected definition on {mainStyle} to jump to %s line 10, got:\n%s", appURI, string(defRes))
	}

	writeRPC(map[string]any{"jsonrpc": "2.0", "method": "exit"})
	_ = pw.Close()
	<-outDone
}

func TestFromCompletionScoping(t *testing.T) {
	srv := NewServer(bytes.NewBuffer(nil), io.Discard)

	// 1. Project WITHOUT _mod.gox: `from "ui" use ` must return empty (no @go/@js/state noise!)
	noModDir := t.TempDir()
	noModURI := pathToFileURI(filepath.Join(noModDir, "core", "App.gox"))
	srv.docs[noModURI] = "mod App\nfrom \"ui\" use \n"
	items := srv.complete(noModURI, 1, len(`from "ui" use `))
	if len(items) != 0 {
		t.Fatalf("expected 0 completions on `from` without _mod.gox, got: %+v", items)
	}

	// 2. Project WITH _mod.gox
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "core", "components")
	_ = os.MkdirAll(uiDir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map { ui -> "./core/components/" }`), 0o644)
	_ = os.WriteFile(filepath.Join(uiDir, "Header.gox"), []byte(`mod ui
export component Header() { return <h1 /> }
`), 0o644)

	appURI := pathToFileURI(filepath.Join(dir, "core", "App.gox"))

	// 2a. `from "` -> returns ["ui"]
	srv.docs[appURI] = "mod App\nfrom \"\n"
	items = srv.complete(appURI, 1, len(`from "`))
	if len(items) != 1 || items[0].Label != "ui" {
		t.Fatalf("expected [ui] on `from \"`, got: %+v", items)
	}

	// 2b. `from "ui" use { ` -> returns ["Header"]
	srv.docs[appURI] = "mod App\nfrom \"ui\" use { \n"
	items = srv.complete(appURI, 1, len(`from "ui" use { `))
	if len(items) != 1 || items[0].Label != "Header" {
		t.Fatalf("expected [Header] on `from \"ui\" use { `, got: %+v", items)
	}

	// 2c. `from "ui" use ` (no brace) -> returns ["ui", "{ ... }"] and NO @go/@js/state
	srv.docs[appURI] = "mod App\nfrom \"ui\" use \n"
	items = srv.complete(appURI, 1, len(`from "ui" use `))
	foundUI, foundBraces, foundNoise := false, false, false
	for _, it := range items {
		switch it.Label {
		case "ui":
			foundUI = true
		case "{ ... }":
			foundBraces = true
		case "@go(...)", "@js(...)", "state", "derived", "export component":
			foundNoise = true
		}
	}
	if !foundUI || !foundBraces || foundNoise {
		t.Fatalf("unexpected items on `from \"ui\" use `: %+v", items)
	}

	// 2d. `from "nonexist" use ` -> returns 0 items
	srv.docs[appURI] = "mod App\nfrom \"nonexist\" use \n"
	items = srv.complete(appURI, 1, len(`from "nonexist" use `))
	if len(items) != 0 {
		t.Fatalf("expected 0 completions for unknown alias `nonexist`, got: %+v", items)
	}
}

func TestStrictImportDiagnosticsAndCSSLSP(t *testing.T) {
	dir := t.TempDir()
	stylesDir := filepath.Join(dir, "core", "styles")
	_ = os.MkdirAll(stylesDir, 0o755)
	cssPath := filepath.Join(stylesDir, "app.css")
	_ = os.WriteFile(cssPath, []byte("body { color: #111; }"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map { css -> "./core/styles/" }`), 0o644)

	appPath := filepath.Join(dir, "core", "App.gox")
	appURI := pathToFileURI(appPath)

	// 1. CSS inside Go `import (...)` must trigger E003
	badDoc := `mod app

import (
    "./styles/app.css"
)

export component App() { return <div /> }
`
	diags := ValidateDocument(appPath, badDoc)
	foundE003 := false
	for _, d := range diags {
		if d.Code == "E003" {
			foundE003 = true
		}
	}
	if !foundE003 {
		t.Fatalf("expected E003 diagnostic for CSS in Go import, got: %+v", diags)
	}

	// 2. Completion inside `from "css" use "` lists `app.css`
	srv := NewServer(bytes.NewBuffer(nil), io.Discard)
	srv.docs[appURI] = "mod app\nfrom \"css\" use \"\n"
	items := srv.complete(appURI, 1, len(`from "css" use "`))
	if len(items) != 1 || items[0].Label != "app.css" {
		t.Fatalf("expected [app.css] completion, got: %+v", items)
	}

	// 3. Ctrl+Click (definition) on `from "css" use "app.css"` jumps to app.css
	srv.docs[appURI] = "mod app\nfrom \"css\" use \"app.css\"\nexport component App() { return <div /> }\n"
	def := srv.definition(appURI, 1, len(`from "css" use "app`))
	raw, _ := json.Marshal(def)
	if !strings.Contains(string(raw), pathToFileURI(cssPath)) {
		t.Fatalf("expected definition to point to %s, got: %s", pathToFileURI(cssPath), string(raw))
	}
}

func TestURIToPathCrossPlatform(t *testing.T) {
	cases := []struct {
		name string
		uri  string
		goos string
		want string
	}{
		{
			name: "unix file URI",
			uri:  "file:///tmp/App.gox",
			goos: "linux",
			want: "/tmp/App.gox",
		},
		{
			name: "windows standard file URI",
			uri:  "file:///C:/Users/dev/App.gox",
			goos: "windows",
			want: `C:\Users\dev\App.gox`,
		},
		{
			name: "windows percent-encoded colon",
			uri:  "file:///c%3A/Users/dev/App.gox",
			goos: "windows",
			want: `c:\Users\dev\App.gox`,
		},
		{
			name: "windows drive as host",
			uri:  "file://C:/Users/dev/App.gox",
			goos: "windows",
			want: `C:\Users\dev\App.gox`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := uriToPathForOS(tc.uri, tc.goos)
			if tc.goos == "linux" {
				got = filepath.ToSlash(got)
			}
			if got != tc.want {
				t.Errorf("uriToPathForOS(%q, %q) = %q, want %q", tc.uri, tc.goos, got, tc.want)
			}
		})
	}
}

func TestTopLevelGoDeclShadowAndE005Diagnostic(t *testing.T) {
	src := `mod app

import "govex/styles"

type Item struct {
	ID int
}

var cardStyle = styles.Style{
	Padding: styles.Px(12),
}

func doubleSum(x int) int {
	return (x + x)
}

export component App() {
	return (
		<div style={cardStyle}>{doubleSum(2)}</div>
	)
}
`
	doc := buildShadowGo(src)
	if !strings.Contains(doc.Code, "return (x + x)") {
		t.Errorf("expected top-level func return(x+x) preserved verbatim in shadow, got:\n%s", doc.Code)
	}
	if strings.Count(doc.Code, "\n") != strings.Count(src, "\n") {
		t.Errorf("shadow line count changed")
	}

	badSrc := `mod app

type Item struct {
	ID int
	Status() string
}

export component App() {
	return <div />
}
`
	diags := ValidateDocument(filepath.Join(t.TempDir(), "App.gox"), badSrc)
	if !diags.ContainsCode("E005") {
		t.Fatalf("expected E005 diagnostic for invalid top-level struct, got: %+v", diags)
	}
}

func TestDerivedShadowAndW033Diagnostic(t *testing.T) {
	src := `mod app

export component App() {
	state selected = 0
	projects := []string{"A", "B"}
	derived current = projects[selected]
	derived label string = current
	return <div>{label}</div>
}
`
	doc := buildShadowGo(src)
	if strings.Count(doc.Code, "\n") != strings.Count(src, "\n") {
		t.Fatalf("shadow line count changed")
	}
	if !strings.Contains(doc.Code, "current := projects[selected]") {
		t.Errorf("expected inferred derived rewritten in shadow Go, got:\n%s", doc.Code)
	}
	if !strings.Contains(doc.Code, "var label string = current") {
		t.Errorf("expected typed derived rewritten in shadow Go, got:\n%s", doc.Code)
	}
	if doc.ColDeltas[5] != len("current := ")-len("derived current = ") {
		t.Errorf("unexpected ColDeltas[5] = %d", doc.ColDeltas[5])
	}
	if doc.ColDeltas[6] != len("var label string = ")-len("derived label string = ") {
		t.Errorf("unexpected ColDeltas[6] = %d", doc.ColDeltas[6])
	}

	appPath := filepath.Join(t.TempDir(), "App.gox")
	staleSrc := `mod app

export component App() {
	state selected = 0
	projects := []string{"A", "B"}
	selectedProject := projects[selected]
	return <div>{selectedProject}</div>
}
`
	diags := ValidateDocument(appPath, staleSrc)
	if !diags.ContainsCode("W033") {
		t.Fatalf("expected W033 diagnostic for stale derived variable, got: %+v", diags)
	}
	if diags[0].Line != 6 {
		t.Errorf("expected W033 on line 6, got line %d", diags[0].Line)
	}

	if cleanDiags := ValidateDocument(appPath, src); len(cleanDiags) != 0 {
		t.Fatalf("expected 0 diagnostics for valid derived syntax, got: %+v", cleanDiags)
	}
}

func TestAppAndRoutesLSPShadowCompletionDefinitionAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "core", "pages"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "core", "layouts"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "core", "admin"), 0o755)

	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map {
	root    -> "./_app.gox"
	layouts -> "./core/layouts/"
	pages   -> "./core/pages/"
	admin   -> "./core/admin/"
}`), 0o644)

	_ = os.WriteFile(filepath.Join(dir, "core", "layouts", "Main.gox"), []byte(`mod layouts
import "govex/router"
export component Main() { return <div><router.Outlet /></div> }
`), 0o644)

	_ = os.WriteFile(filepath.Join(dir, "core", "pages", "Pages.gox"), []byte(`mod pages
import "govex/router"
export component Home() { return <h1>Home</h1> }
export component User(nav *router.Nav, id int) { return <h1>{id}</h1> }
export component NotFound() { return <h1>404</h1> }
`), 0o644)

	adminRouterPath := filepath.Join(dir, "core", "admin", "router.gox")
	_ = os.WriteFile(adminRouterPath, []byte(`mod __route__
from "pages" use { Home }
export routes AdminRoutes {
	"/" -> Home
}
`), 0o644)

	appSrc := `mod __app__

from "layouts" use { Main }
from "pages"   use { Home, User, NotFound }
from "admin"   use { AdminRoutes }

import (
	"govex/router"
	"studio/core/auth"
)

app {
	lang  = "en"
	title = "Studio"
}

routes {
	layout Main
	guard auth.RequireAdmin
	"/"           -> Home
	"/users/{id}" -> User
	"/admin"      -> AdminRoutes
	_             -> NotFound
}
`
	appPath := filepath.Join(dir, "_app.gox")
	_ = os.WriteFile(appPath, []byte(appSrc), 0o644)

	// 1. Shadow Go preserves line count, rewrites govex/router, comments app, rewrites guard -> `_ =`
	doc := buildShadowGo(appSrc)
	if strings.Count(doc.Code, "\n") != strings.Count(appSrc, "\n") {
		t.Fatalf("shadow line count mismatch")
	}
	if !strings.Contains(doc.Code, `"github.com/newoxanamerym/GoVex/pkg/router"`) {
		t.Errorf("expected govex/router rewritten in shadow Go:\n%s", doc.Code)
	}
	if !strings.Contains(doc.Code, "_ = auth.RequireAdmin") {
		t.Errorf("expected guard rewritten to `_ = auth.RequireAdmin`:\n%s", doc.Code)
	}

	// 2. ValidateDocument cleanly validates valid _app.gox and catches E040 / E042
	if diags := ValidateDocument(appPath, appSrc); len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics for valid _app.gox, got: %+v", diags)
	}
	badApp := strings.Replace(appSrc, `"/users/{id}" -> User`, `"/users" -> User`, 1)
	if diags := ValidateDocument(appPath, badApp); !diags.ContainsCode("E040") {
		t.Fatalf("expected E040 diagnostic when {id} is missing, got: %+v", diags)
	}
	conflictApp := strings.Replace(appSrc, `"/admin"      -> AdminRoutes`, `"/users/{slug}" -> Home`, 1)
	if diags := ValidateDocument(appPath, conflictApp); !diags.ContainsCode("E042") {
		t.Fatalf("expected E042 diagnostic on conflicting route params, got: %+v", diags)
	}
	badPathsApp := strings.Replace(appSrc, `title = "Studio"`, "title = \"Studio\"\n\tsrc = \"./missingCore\"\n\tstatic = \"./missingPublic\"", 1)
	if diags := ValidateDocument(appPath, badPathsApp); !diags.ContainsCode("E043") {
		t.Fatalf("expected E043 diagnostic on missing src/static dirs, got: %+v", diags)
	}
	badTransApp := strings.Replace(appSrc, `title = "Studio"`, "title = \"Studio\"\n\ttransitions = \"zoom\"", 1)
	if diags := ValidateDocument(appPath, badTransApp); !diags.ContainsCode("E043") {
		t.Fatalf("expected E043 diagnostic on invalid transitions mode, got: %+v", diags)
	}

	// 3. Completions inside app {}, routes {}, from "admin" use { }, and import ()
	srv := NewServer(strings.NewReader(""), io.Discard)
	appURI := pathToFileURI(appPath)
	srv.docs[appURI] = appSrc

	appItems := srv.complete(appURI, 12, 1) // inside app { ... }
	hasLabel := func(items []completionItem, want string) bool {
		for _, it := range items {
			if it.Label == want {
				return true
			}
		}
		return false
	}
	if !hasLabel(appItems, "titleTemplate") || !hasLabel(appItems, "static") || !hasLabel(appItems, "transitions") {
		t.Errorf("expected app config completions, got: %+v", appItems)
	}

	routeDirectiveItems := srv.complete(appURI, 17, 1) // inside routes { ... }
	if !hasLabel(routeDirectiveItems, "layout") || !hasLabel(routeDirectiveItems, "guard") {
		t.Errorf("expected routes directive completions, got: %+v", routeDirectiveItems)
	}

	routeTargetSrc := strings.Replace(appSrc, `"/"           -> Home`, `"/"           -> `, 1)
	srv.docs[appURI] = routeTargetSrc
	targetItems := srv.complete(appURI, 19, 18) // right after `"/" -> `
	if !hasLabel(targetItems, "Home") || !hasLabel(targetItems, "AdminRoutes") {
		t.Errorf("expected route target completions (Home, AdminRoutes), got: %+v", targetItems)
	}

	fromAdminLine := `from "admin"   use { `
	srv.docs[appURI] = fromAdminLine
	fromItems := srv.complete(appURI, 0, len(fromAdminLine))
	if !hasLabel(fromItems, "AdminRoutes") {
		t.Errorf("expected AdminRoutes in from \"admin\" use { completion, got: %+v", fromItems)
	}

	srv.docs[appURI] = "import (\n\t\"\n)"
	impItems := srv.complete(appURI, 1, 2)
	if !hasLabel(impItems, "govex/router") {
		t.Errorf("expected govex/router in Go import completion, got: %+v", impItems)
	}

	// 4. Go-to-Definition on AdminRoutes in `_app.gox` jumps to `core/admin/router.gox`
	srv.docs[appURI] = appSrc
	loc := srv.definition(appURI, 4, 21) // `from "admin"   use { AdminRoutes }`
	locMap, _ := loc.(map[string]any)
	if locMap == nil || locMap["uri"] != pathToFileURI(adminRouterPath) {
		t.Fatalf("expected Go-to-Definition to jump to %s, got: %#v", pathToFileURI(adminRouterPath), loc)
	}
}

func TestJSXRouterCompletionHoverAndDefinition(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "core", "layouts"), 0o755)
	layoutPath := filepath.Join(dir, "core", "layouts", "Main.gox")

	src := `mod layouts

import "govex/router"

export component Main() {
	return (
		<div>
			<router. />
			<router.Link to="/">Home</router.Link>
			<router.Link 
			<router.Outlet />
		</div>
	)
}
`
	srv := NewServer(strings.NewReader(""), io.Discard)
	uri := pathToFileURI(layoutPath)
	srv.docs[uri] = src

	findItem := func(items []completionItem, label string) (completionItem, bool) {
		for _, it := range items {
			if it.Label == label {
				return it, true
			}
		}
		return completionItem{}, false
	}

	// 1. Completion inside `<router. />` returns Outlet/Link without duplicating `/>`
	items := srv.complete(uri, 7, 11) // right after `<router.` on `<router. />`
	outlet, okO := findItem(items, "Outlet")
	link, okL := findItem(items, "Link")
	if !okO || !okL {
		t.Fatalf("expected Outlet and Link completions on <router. />, got: %+v", items)
	}
	if outlet.InsertText != "Outlet" || link.InsertText != "Link" {
		t.Errorf("expected plain InsertText when `/>` follows cursor, got outlet=%q link=%q", outlet.InsertText, link.InsertText)
	}

	// 2. Completion inside `<router.Link ` returns LinkProps attributes
	attrItems := srv.complete(uri, 9, 16) // right after `<router.Link `
	if _, ok := findItem(attrItems, "activeStyle"); !ok {
		t.Errorf("expected activeStyle attr completion on <router.Link, got: %+v", attrItems)
	}
	if _, ok := findItem(attrItems, "to"); !ok {
		t.Errorf("expected to attr completion on <router.Link, got: %+v", attrItems)
	}

	// 3. Hover on `<router.Outlet />` and `<router.Link>` returns documentation
	if h := srv.goxSymbolHover(uri, src, 10, 14); h == nil {
		t.Errorf("expected hover docs for <router.Outlet />")
	}
	if h := srv.goxSymbolHover(uri, src, 8, 12); h == nil {
		t.Errorf("expected hover docs for <router.Link>")
	}

	// 4. Ctrl+Click (definition) on `Outlet` and `Link` jumps to pkg/router/components.go
	defOutlet, _ := srv.goxRouterDefinition(uri, src, 10, 14).(map[string]any)
	if defOutlet == nil || !strings.HasSuffix(fmt.Sprint(defOutlet["uri"]), "/pkg/router/components.go") {
		t.Fatalf("expected definition of <router.Outlet /> in pkg/router/components.go, got: %#v", defOutlet)
	}
	defLink, _ := srv.goxRouterDefinition(uri, src, 8, 12).(map[string]any)
	if defLink == nil || !strings.HasSuffix(fmt.Sprint(defLink["uri"]), "/pkg/router/components.go") {
		t.Fatalf("expected definition of <router.Link> in pkg/router/components.go, got: %#v", defLink)
	}
}

func TestAccessibilityDiagnosticsW034ToW036(t *testing.T) {
	appPath := filepath.Join(t.TempDir(), "App.gox")

	badSrc := `mod app

import "govex/router"

export component App() {
	return (
		<div>
			<img src="/logo.png" />
			<button onClick={() => {}}>Save</button>
			<a onClick={() => {}}>Open</a>
			<router.Link href="/about">About</router.Link>
		</div>
	)
}
`
	diags := ValidateDocument(appPath, badSrc)
	want := []struct {
		code string
		line int
	}{
		{"W034", 8},
		{"W035", 9},
		{"W036", 10},
		{"W036", 11},
	}
	if len(diags) != len(want) {
		t.Fatalf("expected %d a11y diagnostics, got %d: %+v", len(want), len(diags), diags)
	}
	for i, d := range diags {
		if d.Severity != diag.Warning {
			t.Errorf("diag[%d] severity = %v, want Warning", i, d.Severity)
		}
		if d.Code != want[i].code || d.Line != want[i].line {
			t.Errorf("diag[%d] = (%s, line %d), want (%s, line %d)", i, d.Code, d.Line, want[i].code, want[i].line)
		}
	}

	validSrc := `mod app

import "govex/router"

export component App() {
	return (
		<div>
			<img src="/logo.png" alt="Logo" />
			<img src="/deco.png" alt="" />
			<button type="button" onClick={() => {}}>Save</button>
			<a href="/docs">Docs</a>
			<router.Link to="/about">About</router.Link>
		</div>
	)
}
`
	if cleanDiags := ValidateDocument(appPath, validSrc); len(cleanDiags) != 0 {
		t.Fatalf("expected 0 diagnostics for valid accessible markup, got: %+v", cleanDiags)
	}
}

func TestAccessibilityDiagnosticsW037W038(t *testing.T) {
	appPath := filepath.Join(t.TempDir(), "App.gox")

	badSrc := `mod app

export component App(tags []string) {
	if len(tags) == 0 {
		return <textarea></textarea>
	}
	return (
		<div>
			<input placeholder="Search" />
			<select><option>A</option></select>
			@go(for _, tag := range tags { <span onClick={() => {}}>{tag}</span> })
			<div onClick={() => {}}>Open</div>
		</div>
	)
}
`
	diags := ValidateDocument(appPath, badSrc)
	want := []struct {
		code string
		line int
	}{
		{"W037", 9},
		{"W037", 10},
		{"W038", 11},
		{"W038", 12},
		{"W037", 5},
	}
	if len(diags) != len(want) {
		t.Fatalf("expected %d a11y diagnostics, got %d: %+v", len(want), len(diags), diags)
	}
	for i, d := range diags {
		if d.Severity != diag.Warning {
			t.Errorf("diag[%d] severity = %v, want Warning", i, d.Severity)
		}
		if d.Code != want[i].code || d.Line != want[i].line {
			t.Errorf("diag[%d] = (%s, line %d), want (%s, line %d)", i, d.Code, d.Line, want[i].code, want[i].line)
		}
	}

	validSrc := `mod app

export component App() {
	return (
		<div>
			<label>Search <input type="search" /></label>
			<input aria-label="Quantity" type="number" />
			<label for="notes">Notes</label>
			<textarea id="notes"></textarea>
			<input type="hidden" name="csrf" value="x" />
			<div role="button" tabindex="0" onClick={() => {}}>Open</div>
		</div>
	)
}
`
	if cleanDiags := ValidateDocument(appPath, validSrc); len(cleanDiags) != 0 {
		t.Fatalf("expected 0 diagnostics for valid accessible markup, got: %+v", cleanDiags)
	}
}

func TestFlowShadowGoAndCompletions(t *testing.T) {
	src := `mod app

import "govex/flow"

export component App() {
	flow cart = store.Cart
	derived flow count = store.CartCount
	return <div>{cart.Data.Total} ({count})</div>
}
`
	doc := buildShadowGo(src)
	if strings.Count(doc.Code, "\n") != strings.Count(src, "\n") {
		t.Fatalf("shadow Go line count changed")
	}
	if !strings.Contains(doc.Code, `"github.com/newoxanamerym/GoVex/pkg/flow"`) {
		t.Errorf("expected govex/flow import rewrite in shadow Go:\n%s", doc.Code)
	}
	if !strings.Contains(doc.Code, `cart := (store.Cart).Use(nil)`) {
		t.Errorf("expected flow decl rewrite in shadow Go:\n%s", doc.Code)
	}
	if !strings.Contains(doc.Code, `count := (store.CartCount).Use(nil).Data`) {
		t.Errorf("expected derived flow decl rewrite in shadow Go:\n%s", doc.Code)
	}

	srv := NewServer(strings.NewReader(""), io.Discard)
	appPath := filepath.Join(t.TempDir(), "App.gox")
	uri := pathToFileURI(appPath)
	srv.docs[uri] = src

	items := srv.complete(uri, 5, 1)
	hasLabel := func(want string) bool {
		for _, it := range items {
			if it.Label == want {
				return true
			}
		}
		return false
	}
	if !hasLabel("flow") || !hasLabel("derived flow") {
		t.Errorf("expected flow and derived flow completions, got: %+v", items)
	}

	impSrc := `mod app

import (
	"govex/"
)

export component App() { return <div /> }
`
	srv.docs[uri] = impSrc
	impItems := srv.complete(uri, 3, 2)
	foundFlowImp := false
	for _, it := range impItems {
		if it.Label == "govex/flow" {
			foundFlowImp = true
			break
		}
	}
	if !foundFlowImp {
		t.Errorf("expected govex/flow completion inside Go import block, got: %+v", impItems)
	}
}

// readRPCOutput parses every Content-Length framed JSON-RPC message written to out and resets it.
func readRPCOutput(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var msgs []map[string]any
	r := bufio.NewReader(bytes.NewReader(out.Bytes()))
	for {
		n := -1
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				out.Reset()
				return msgs
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			fmt.Sscanf(line, "Content-Length: %d", &n)
		}
		if n < 0 {
			t.Fatalf("missing Content-Length in server output")
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			t.Fatalf("short JSON-RPC body: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("invalid JSON-RPC body %s: %v", body, err)
		}
		msgs = append(msgs, m)
	}
}

// openForCodeActions stores text as an open document and returns the diagnostics the server publishes for it.
func openForCodeActions(t *testing.T, srv *Server, out *bytes.Buffer, uri, text string) []any {
	t.Helper()
	srv.docs[uri] = text
	srv.publishDiagnostics(uri, text, false)
	for _, m := range readRPCOutput(t, out) {
		if m["method"] != "textDocument/publishDiagnostics" {
			continue
		}
		params, _ := m["params"].(map[string]any)
		if params["uri"] != uri {
			continue
		}
		diags, _ := params["diagnostics"].([]any)
		return diags
	}
	t.Fatalf("no publishDiagnostics notification for %s", uri)
	return nil
}

// requestCodeActions sends a textDocument/codeAction request through the message handler and returns its result.
func requestCodeActions(t *testing.T, srv *Server, out *bytes.Buffer, uri string, diags []any) []any {
	t.Helper()
	params, _ := json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"range": map[string]any{
			"start": map[string]any{"line": 0, "character": 0},
			"end":   map[string]any{"line": 0, "character": 0},
		},
		"context": map[string]any{"diagnostics": diags},
	})
	srv.handleMessage(rpcMessage{JSONRPC: "2.0", ID: json.RawMessage("42"), Method: "textDocument/codeAction", Params: params})
	for _, m := range readRPCOutput(t, out) {
		if id, ok := m["id"].(float64); !ok || id != 42 {
			continue
		}
		actions, ok := m["result"].([]any)
		if !ok {
			t.Fatalf("codeAction result is not an array: %#v", m["result"])
		}
		return actions
	}
	t.Fatalf("no response to textDocument/codeAction")
	return nil
}

func diagnosticsWithCode(diags []any, code string) []any {
	var out []any
	for _, d := range diags {
		if m, ok := d.(map[string]any); ok && m["code"] == code {
			out = append(out, d)
		}
	}
	return out
}

// applyTextEdits applies LSP text edits (UTF-16 positions) to text.
func applyTextEdits(t *testing.T, text string, edits []any) string {
	t.Helper()
	lines := strings.SplitAfter(text, "\n")
	offset := func(pos map[string]any) int {
		line := int(pos["line"].(float64))
		char := int(pos["character"].(float64))
		if line >= len(lines) {
			t.Fatalf("edit line %d out of range", line)
		}
		base := 0
		for _, l := range lines[:line] {
			base += len(l)
		}
		units := 0
		for i, r := range lines[line] {
			if units == char {
				return base + i
			}
			if r >= 0x10000 {
				units += 2
			} else {
				units++
			}
		}
		if units == char {
			return base + len(lines[line])
		}
		t.Fatalf("edit character %d out of range on line %d", char, line)
		return 0
	}
	type span struct {
		start, end int
		newText    string
	}
	var spans []span
	for _, e := range edits {
		em := e.(map[string]any)
		rng := em["range"].(map[string]any)
		spans = append(spans, span{
			start:   offset(rng["start"].(map[string]any)),
			end:     offset(rng["end"].(map[string]any)),
			newText: em["newText"].(string),
		})
	}
	for i := len(spans) - 1; i >= 0; i-- {
		for j := 0; j < i; j++ {
			if spans[j].start > spans[j+1].start {
				spans[j], spans[j+1] = spans[j+1], spans[j]
			}
		}
	}
	for i := len(spans) - 1; i >= 0; i-- {
		s := spans[i]
		text = text[:s.start] + s.newText + text[s.end:]
	}
	return text
}

// onlyQuickFix checks the shared shape of a quick fix and returns its edits for uri.
func onlyQuickFix(t *testing.T, actions []any, diag any, uri string) []any {
	t.Helper()
	if len(actions) != 1 {
		t.Fatalf("expected exactly 1 code action, got %d: %#v", len(actions), actions)
	}
	action := actions[0].(map[string]any)
	if action["kind"] != "quickfix" {
		t.Errorf("code action kind = %v, want quickfix", action["kind"])
	}
	if action["isPreferred"] != true {
		t.Errorf("expected isPreferred quick fix, got %#v", action["isPreferred"])
	}
	if title, _ := action["title"].(string); title == "" {
		t.Errorf("expected a code action title")
	}
	echoed, _ := action["diagnostics"].([]any)
	gotDiag, _ := json.Marshal(echoed)
	wantDiag, _ := json.Marshal([]any{diag})
	if string(gotDiag) != string(wantDiag) {
		t.Errorf("code action diagnostics = %s, want %s", gotDiag, wantDiag)
	}
	edit, _ := action["edit"].(map[string]any)
	changes, _ := edit["changes"].(map[string]any)
	if len(changes) != 1 {
		t.Fatalf("expected edits for exactly one document, got %#v", changes)
	}
	edits, ok := changes[uri].([]any)
	if !ok || len(edits) == 0 {
		t.Fatalf("expected edits keyed by %s, got %#v", uri, changes)
	}
	return edits
}

func TestInitializeAdvertisesCodeActionProvider(t *testing.T) {
	var out bytes.Buffer
	srv := NewServer(bytes.NewBuffer(nil), &out)
	srv.gopls = nil
	srv.handleMessage(rpcMessage{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "initialize", Params: json.RawMessage("{}")})
	msgs := readRPCOutput(t, &out)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 initialize response, got %d", len(msgs))
	}
	result, _ := msgs[0]["result"].(map[string]any)
	caps, _ := result["capabilities"].(map[string]any)
	if caps["codeActionProvider"] != true {
		t.Fatalf("expected codeActionProvider: true in capabilities, got: %#v", caps)
	}
}

func TestCodeActionQuickFixW033(t *testing.T) {
	var out bytes.Buffer
	srv := NewServer(bytes.NewBuffer(nil), &out)
	srv.gopls = nil
	appPath := filepath.Join(t.TempDir(), "App.gox")
	uri := pathToFileURI(appPath)

	src := "mod app\n\nexport component App() {\n\tstate selected = 0\n\tprojects := []string{\"A\", \"B\"}\n\tselectedProject := projects[selected]\n\tvar label string = \"Projet \" + projects[selected] // é\n\treturn <div>{selectedProject}{label}</div>\n}\n"
	diags := openForCodeActions(t, srv, &out, uri, src)
	w033 := diagnosticsWithCode(diags, "W033")
	if len(w033) != 2 {
		t.Fatalf("expected W033 diagnostics for both stale declarations, got: %#v", diags)
	}

	// `name := expr` -> `derived name = expr`
	edits := onlyQuickFix(t, requestCodeActions(t, srv, &out, uri, w033[:1]), w033[0], uri)
	fixed := applyTextEdits(t, src, edits)
	if want := strings.Replace(src, "\tselectedProject := projects[selected]", "\tderived selectedProject = projects[selected]", 1); fixed != want {
		t.Fatalf("unexpected W033 fix result:\n%s\nwant:\n%s", fixed, want)
	}

	// `var name type = expr` -> `derived name type = expr`
	edits = onlyQuickFix(t, requestCodeActions(t, srv, &out, uri, w033[1:2]), w033[1], uri)
	fixed = applyTextEdits(t, fixed, edits)
	if !strings.Contains(fixed, "\tderived label string = \"Projet \" + projects[selected] // é\n") {
		t.Fatalf("unexpected typed W033 fix result:\n%s", fixed)
	}
	for _, d := range ValidateDocument(appPath, fixed) {
		t.Errorf("expected no diagnostics after applying both quick fixes, got: %+v", d)
	}

	// A line that no longer matches the diagnostic gets no edit.
	srv.docs[uri] = strings.Replace(src, "selectedProject := projects[selected]", "other := projects[selected]", 1)
	if actions := requestCodeActions(t, srv, &out, uri, w033[:1]); len(actions) != 0 {
		t.Fatalf("expected no code action for a changed line, got: %#v", actions)
	}

	// Several statements on one line cannot be moved into a single derived expression.
	multiSrc := strings.Replace(src, "selectedProject := projects[selected]", "selectedProject := projects[selected]; _ = selectedProject", 1)
	multiDiags := diagnosticsWithCode(openForCodeActions(t, srv, &out, uri, multiSrc), "W033")
	if len(multiDiags) == 0 {
		t.Fatalf("expected W033 for the multi-statement line")
	}
	if actions := requestCodeActions(t, srv, &out, uri, multiDiags[:1]); len(actions) != 0 {
		t.Fatalf("expected no code action for a multi-statement line, got: %#v", actions)
	}
}

func TestCodeActionQuickFixE031ExportsTargetComponent(t *testing.T) {
	var out bytes.Buffer
	srv := NewServer(bytes.NewBuffer(nil), &out)
	srv.gopls = nil
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "core", "components")
	_ = os.MkdirAll(uiDir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map { ui -> "./core/components/" }`), 0o644)
	headerPath := filepath.Join(uiDir, "Header.gox")
	headerSrc := "mod ui\n\ncomponent Header() { return <h1 /> }\n"
	_ = os.WriteFile(headerPath, []byte(headerSrc), 0o644)
	headerURI := pathToFileURI(headerPath)

	appPath := filepath.Join(dir, "core", "App.gox")
	appURI := pathToFileURI(appPath)
	appSrc := "mod app\nfrom \"ui\" use { Header }\nexport component App() { return <Header /> }\n"
	e031 := diagnosticsWithCode(openForCodeActions(t, srv, &out, appURI, appSrc), "E031")
	if len(e031) != 1 {
		t.Fatalf("expected 1 E031 diagnostic, got: %#v", e031)
	}

	edits := onlyQuickFix(t, requestCodeActions(t, srv, &out, appURI, e031), e031[0], headerURI)
	exported := applyTextEdits(t, headerSrc, edits)
	if want := "mod ui\n\nexport component Header() { return <h1 /> }\n"; exported != want {
		t.Fatalf("unexpected E031 fix result:\n%s\nwant:\n%s", exported, want)
	}
	_ = os.WriteFile(headerPath, []byte(exported), 0o644)
	if d := ValidateDocument(appPath, appSrc); d.ContainsCode("E031") {
		t.Fatalf("expected E031 to be resolved after applying the fix, got: %+v", d)
	}
	_ = os.WriteFile(headerPath, []byte(headerSrc), 0o644)

	// An open, edited buffer of the target file whose line no longer matches gets no edit.
	srv.docs[headerURI] = "mod ui\n\n// moved\ncomponent Header() { return <h1 /> }\n"
	if actions := requestCodeActions(t, srv, &out, appURI, e031); len(actions) != 0 {
		t.Fatalf("expected no code action when the target buffer changed, got: %#v", actions)
	}
	delete(srv.docs, headerURI)

	// Unexported `routes` blocks get the same fix.
	adminDir := filepath.Join(dir, "core", "admin")
	_ = os.MkdirAll(adminDir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte("map {\n    ui -> \"./core/components/\"\n    admin -> \"./core/admin/\"\n}"), 0o644)
	routerPath := filepath.Join(adminDir, "router.gox")
	routerSrc := "mod __route__\nfrom \"ui\" use { Header }\n\nroutes AdminRoutes {\n\t\"/\" -> Header\n}\n"
	_ = os.WriteFile(routerPath, []byte(routerSrc), 0o644)
	_ = os.WriteFile(headerPath, []byte(exported), 0o644)
	routesSrc := "mod app\nfrom \"admin\" use { AdminRoutes }\nexport component App() { return <div /> }\n"
	routesDiags := diagnosticsWithCode(openForCodeActions(t, srv, &out, appURI, routesSrc), "E031")
	if len(routesDiags) != 1 {
		t.Fatalf("expected 1 E031 diagnostic for unexported routes, got: %#v", routesDiags)
	}
	edits = onlyQuickFix(t, requestCodeActions(t, srv, &out, appURI, routesDiags), routesDiags[0], pathToFileURI(routerPath))
	if got, want := applyTextEdits(t, routerSrc, edits), strings.Replace(routerSrc, "\nroutes AdminRoutes", "\nexport routes AdminRoutes", 1); got != want {
		t.Fatalf("unexpected routes E031 fix result:\n%s\nwant:\n%s", got, want)
	}

	// Diagnostics without a supported fix get no code action.
	e001 := diagnosticsWithCode(openForCodeActions(t, srv, &out, appURI, "mod app\nfrom \"uii\" use { Header }\nexport component App() { return <div /> }\n"), "E001")
	if len(e001) == 0 {
		t.Fatalf("expected an E001 diagnostic")
	}
	if actions := requestCodeActions(t, srv, &out, appURI, e001); len(actions) != 0 {
		t.Fatalf("expected no code action for E001, got: %#v", actions)
	}
}

func TestUTF16Len(t *testing.T) {
	cases := map[string]int{"": 0, "\t": 1, "é": 1, "名前": 2, "𝄞": 2, "a𝄞b": 4}
	for in, want := range cases {
		if got := utf16Len(in); got != want {
			t.Errorf("utf16Len(%q) = %d, want %d", in, got, want)
		}
	}
}
