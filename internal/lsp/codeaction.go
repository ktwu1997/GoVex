package lsp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/newoxanamerym/GoVex/internal/parser"
)

// codeActionDiagnostic is the part of a client-echoed diagnostic that quick fixes read.
type codeActionDiagnostic struct {
	Range   lspRange        `json:"range"`
	Code    json.RawMessage `json:"code"`
	Source  string          `json:"source"`
	Message string          `json:"message"`
}

type textEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type workspaceEdit struct {
	Changes map[string][]textEdit `json:"changes"`
}

type codeAction struct {
	Title       string            `json:"title"`
	Kind        string            `json:"kind"`
	Diagnostics []json.RawMessage `json:"diagnostics"`
	IsPreferred bool              `json:"isPreferred,omitempty"`
	Edit        workspaceEdit     `json:"edit"`
}

var (
	// Message of W033 (internal/vex/lint.go).
	staleDeclMsgRe = regexp.MustCompile(`^variable "([^"]+)" reads reactive state during mount only`)
	// Hint of E031 (internal/vex/imports.go, jsx.go, routes.go).
	exportHintRe = regexp.MustCompile(`add "export" before "(component|routes) ([^"\s]+)" \(([^()]+):(\d+)\)`)
)

// codeActions returns quick fixes for the Vex diagnostics the client sent in a
// textDocument/codeAction request. A fix is only offered when its edit can be computed exactly.
func (s *Server) codeActions(uri string, diagnostics []json.RawMessage, only []string) []codeAction {
	actions := []codeAction{}
	if !quickFixRequested(only) {
		return actions
	}
	text, ok := s.docs[uri]
	if !ok {
		return actions
	}
	for _, raw := range diagnostics {
		var d codeActionDiagnostic
		if json.Unmarshal(raw, &d) != nil || d.Source != "vex" {
			continue
		}
		var code string
		if json.Unmarshal(d.Code, &code) != nil {
			continue
		}
		var action *codeAction
		switch code {
		case "W033":
			action = staleDeclQuickFix(uri, text, d)
		case "E031":
			action = s.exportQuickFix(uri, text, d)
		}
		if action != nil {
			action.Kind = "quickfix"
			action.IsPreferred = true
			action.Diagnostics = []json.RawMessage{raw}
			actions = append(actions, *action)
		}
	}
	return actions
}

func quickFixRequested(only []string) bool {
	if len(only) == 0 {
		return true
	}
	for _, kind := range only {
		if kind == "" || kind == "quickfix" {
			return true
		}
	}
	return false
}

// staleDeclQuickFix rewrites `name := expr` / `var name [type] = expr` to `derived name [type] = expr` (W033).
func staleDeclQuickFix(uri, text string, d codeActionDiagnostic) *codeAction {
	m := staleDeclMsgRe.FindStringSubmatch(d.Message)
	if m == nil {
		return nil
	}
	name := m[1]
	lineNum := d.Range.Start.Line
	line, ok := lineAt(text, lineNum)
	if !ok {
		return nil
	}
	indentEnd := len(line) - len(strings.TrimLeft(line, " \t"))
	rest := line[indentEnd:]

	var start, end int
	var newText, rhs string
	if decl, ok := cutKeyword(rest, "var"); ok {
		// `var name [type] = expr`: replace the `var` keyword only.
		if !hasIdentPrefix(decl, name) {
			return nil
		}
		eq := strings.IndexByte(decl, '=')
		if eq == -1 || strings.Contains(decl[:eq], ",") || strings.HasPrefix(decl[eq:], "==") {
			return nil
		}
		start, end, newText = indentEnd, indentEnd+len("var"), "derived"
		rhs = decl[eq+1:]
	} else if hasIdentPrefix(rest, name) {
		// `name := expr`: replace `name :=` with `derived name =`.
		afterName := rest[len(name):]
		op := strings.TrimLeft(afterName, " \t")
		if !strings.HasPrefix(op, ":=") {
			return nil
		}
		start = indentEnd
		end = indentEnd + len(name) + (len(afterName) - len(op)) + len(":=")
		newText = "derived " + name + " ="
		rhs = op[len(":="):]
	} else {
		return nil
	}
	if !singleExprRHS(rhs) {
		return nil
	}

	return &codeAction{
		Title: fmt.Sprintf("Change %q to derived state", name),
		Edit: workspaceEdit{Changes: map[string][]textEdit{
			uri: {{
				Range: lspRange{
					Start: lspPosition{Line: lineNum, Character: utf16Len(line[:start])},
					End:   lspPosition{Line: lineNum, Character: utf16Len(line[:end])},
				},
				NewText: newText,
			}},
		}},
	}
}

// singleExprRHS reports whether rhs is a non-empty expression with no second statement
// or block comment on the line, so it can become a derived expression unchanged.
func singleExprRHS(rhs string) bool {
	rhs = strings.TrimSpace(rhs)
	if rhs == "" || strings.HasPrefix(rhs, "func(") || strings.HasPrefix(rhs, "func ") {
		return false
	}
	var inStr byte
	for i := 0; i < len(rhs); i++ {
		ch := rhs[i]
		if inStr != 0 {
			if ch == '\\' && inStr != '`' {
				i++
			} else if ch == inStr {
				inStr = 0
			}
			continue
		}
		switch {
		case ch == '"' || ch == '\'' || ch == '`':
			inStr = ch
		case ch == '/' && i+1 < len(rhs) && rhs[i+1] == '/':
			return true
		case ch == '/' && i+1 < len(rhs) && rhs[i+1] == '*':
			return false
		case ch == ';':
			return false
		}
	}
	return true
}

// exportQuickFix inserts `export ` before the unexported component or routes block named in an
// E031 hint. The edit targets the declaring .gox file, which is usually not the current document.
func (s *Server) exportQuickFix(uri, text string, d codeActionDiagnostic) *codeAction {
	m := exportHintRe.FindStringSubmatch(d.Message)
	if m == nil {
		return nil
	}
	keyword, name, base := m[1], m[2], m[3]
	declLine, err := strconv.Atoi(m[4])
	if err != nil || declLine < 1 || filepath.Base(base) != base {
		return nil
	}
	srcPath := uriToPath(uri)
	if srcPath == "" {
		return nil
	}
	mf := findModFileUp(filepath.Dir(srcPath))
	if mf == nil {
		return nil
	}
	file, err := parser.Parse(text)
	if err != nil {
		return nil
	}

	// Look for the declaring file the same way the compiler scans import targets.
	seen := make(map[string]bool)
	var matches []string
	for _, imp := range file.GoxImports {
		if imp.IsCSS {
			continue
		}
		target, err := mf.Resolve(imp.From)
		if err != nil {
			continue
		}
		info, err := os.Stat(target)
		if err != nil {
			continue
		}
		candidate := ""
		if info.IsDir() {
			candidate = filepath.Join(target, base)
		} else if filepath.Base(target) == base {
			candidate = target
		}
		if candidate == "" {
			continue
		}
		candidate = filepath.Clean(candidate)
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		if declaresUnexported(candidate, keyword, name, declLine) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) != 1 {
		return nil
	}

	targetURI, targetText, ok := s.documentText(matches[0])
	if !ok {
		return nil
	}
	line, ok := lineAt(targetText, declLine-1)
	if !ok {
		return nil
	}
	indentEnd := len(line) - len(strings.TrimLeft(line, " \t"))
	decl, ok := cutKeyword(line[indentEnd:], keyword)
	if !ok || !hasIdentPrefix(decl, name) {
		return nil
	}
	pos := lspPosition{Line: declLine - 1, Character: utf16Len(line[:indentEnd])}

	return &codeAction{
		Title: fmt.Sprintf("Export %s %s in %s", keyword, name, base),
		Edit: workspaceEdit{Changes: map[string][]textEdit{
			targetURI: {{Range: lspRange{Start: pos, End: pos}, NewText: "export "}},
		}},
	}
}

// declaresUnexported reports whether the .gox file at path declares an unexported
// component or routes block with the given name on the given line.
func declaresUnexported(path, keyword, name string, line int) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	f, err := parser.Parse(string(data))
	if err != nil {
		return false
	}
	if keyword == "routes" {
		for _, rb := range f.Routes {
			if rb.Name == name {
				return !rb.Exported && rb.Line == line
			}
		}
		return false
	}
	for _, c := range f.Components {
		if c.Name == name {
			return !c.Exported && c.Line == line
		}
	}
	return false
}

// documentText returns the URI and text of path, preferring the editor's open buffer.
func (s *Server) documentText(path string) (string, string, bool) {
	for uri, text := range s.docs {
		if p := uriToPath(uri); p != "" && samePath(filepath.Clean(p), path) {
			return uri, text, true
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", false
	}
	return pathToFileURI(path), string(data), true
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// lineAt returns the 0-based line of text without its line terminator.
func lineAt(text string, line int) (string, bool) {
	lines := strings.Split(text, "\n")
	if line < 0 || line >= len(lines) {
		return "", false
	}
	return strings.TrimSuffix(lines[line], "\r"), true
}

// cutKeyword strips keyword and the horizontal space after it from the start of s.
func cutKeyword(s, keyword string) (string, bool) {
	rest, ok := strings.CutPrefix(s, keyword)
	if !ok || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return "", false
	}
	return strings.TrimLeft(rest, " \t"), true
}

// hasIdentPrefix reports whether s starts with the identifier name as a whole word.
func hasIdentPrefix(s, name string) bool {
	if name == "" || !strings.HasPrefix(s, name) {
		return false
	}
	if len(s) == len(name) {
		return true
	}
	next := s[len(name)]
	return !(next == '_' || (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || (next >= '0' && next <= '9') || next >= 0x80)
}

// utf16Len returns the length of s in UTF-16 code units, the unit of LSP character offsets.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
