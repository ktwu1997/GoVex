package vex

import (
	"bytes"
	"fmt"
	"go/ast"
	goparser "go/parser"
	"go/token"
	"os"
	"strings"

	"github.com/newoxanamerym/GoVex/internal/parser"
)

func (c *compiler) emitComponent(comp *parser.Component) error {
	structName := comp.Name + "Component"
	ctorName := "New" + comp.Name
	if !comp.Exported {
		structName = lowerFirst(comp.Name) + "Component"
		ctorName = "new" + upperFirst(comp.Name)
	}

	// Component wrapper struct implementing goxrt.Component
	fmt.Fprintf(&c.buf, "type %s struct {\n", structName)
	c.buf.WriteString("\tCtx    *goxrt.Context\n")
	c.buf.WriteString("\trender func(w io.Writer) error\n")
	c.buf.WriteString("}\n\n")

	fmt.Fprintf(&c.buf, "func (c *%s) Render(w io.Writer) error {\n", structName)
	c.buf.WriteString("\treturn c.render(w)\n")
	c.buf.WriteString("}\n\n")

	if css := c.collectCSS(comp); css != "" {
		fmt.Fprintf(&c.buf, "func (c *%s) Styles() string {\n", structName)
		fmt.Fprintf(&c.buf, "\treturn %q\n", css)
		c.buf.WriteString("}\n\n")
	}

	// Constructor signature: NewTaskBoard(ctx *goxrt.Context, projectID int) *TaskBoardComponent
	fmt.Fprintf(&c.buf, "func %s(ctx *goxrt.Context", ctorName)
	for _, p := range comp.Params {
		fmt.Fprintf(&c.buf, ", %s %s", p.Name, p.Type)
	}
	fmt.Fprintf(&c.buf, ") *%s {\n", structName)
	c.buf.WriteString("\tif ctx == nil {\n")
	c.buf.WriteString("\t\tctx = goxrt.NewContext()\n")
	c.buf.WriteString("\t}\n")
	fmt.Fprintf(&c.buf, "\tcomp := &%s{Ctx: ctx}\n\n", structName)

	c.boolStates = make(map[string]bool, len(comp.States))
	c.numericStates = make(map[string]string)
	for _, st := range comp.States {
		t := strings.TrimSpace(st.Type)
		initVal := strings.TrimSpace(st.Init)
		if t == "bool" || initVal == "true" || initVal == "false" {
			c.boolStates[st.Name] = true
		} else if nt := numericBindType(st); nt != "" {
			c.numericStates[st.Name] = nt
		}
	}

	// Pre-render the main view into a buffer so we discover all bind={...} fields and event handlers
	var viewBuf bytes.Buffer
	if err := c.emitView(&viewBuf, comp.View); err != nil {
		return err
	}

	// Emit state declarations and Go logic.
	// Note: In a component, early returns may appear before state declarations (e.g. `tasks, err := db.GetTasks(...)`),
	// so we split GoLogic if needed or emit state declarations right before handlers.
	// To preserve exact user ordering when state depends on vars from GoLogic (like `state items = tasks`),
	// we emit the setup part of GoLogic, then state/derived declarations, then the remaining GoLogic.
	setupLogic, handlerLogic := splitLogicForStates(comp.GoLogic, comp.States, comp.Derived, comp.Flows)

	if setupLogic != "" {
		rewritten, err := c.rewriteGoLogic(setupLogic, comp)
		if err != nil {
			return err
		}
		c.buf.WriteString(rewritten)
		c.buf.WriteString("\n\n")
	}

	for _, st := range comp.States {
		if st.Type != "" {
			fmt.Fprintf(&c.buf, "\tvar %s %s = %s\n", st.Name, st.Type, st.Init)
		} else {
			fmt.Fprintf(&c.buf, "\t%s := %s\n", st.Name, st.Init)
		}
		fmt.Fprintf(&c.buf, "\t_ = %s\n", st.Name)
		if c.boundFields[st.Name] {
			// Numeric setters ignore input that does not parse (e.g. "" or "-" while typing) and keep the last valid value.
			switch {
			case c.boolStates[st.Name]:
				fmt.Fprintf(&c.buf, "\tctx.RegisterBinder(%q, func(v string) { %s = (v == \"true\") })\n", st.Name, st.Name)
			case c.numericStates[st.Name] == "int":
				c.usesStrconv = true
				fmt.Fprintf(&c.buf, "\tctx.RegisterBinder(%q, func(v string) { if __n, __err := strconv.Atoi(v); __err == nil { %s = __n } })\n", st.Name, st.Name)
			case c.numericStates[st.Name] == "int64":
				c.usesStrconv = true
				fmt.Fprintf(&c.buf, "\tctx.RegisterBinder(%q, func(v string) { if __n, __err := strconv.ParseInt(v, 10, 64); __err == nil { %s = __n } })\n", st.Name, st.Name)
			case c.numericStates[st.Name] == "float64":
				c.usesStrconv = true
				c.usesMath = true
				fmt.Fprintf(&c.buf, "\tctx.RegisterBinder(%q, func(v string) { if __f, __err := strconv.ParseFloat(v, 64); __err == nil && !math.IsNaN(__f) && !math.IsInf(__f, 0) { %s = __f } })\n", st.Name, st.Name)
			default:
				fmt.Fprintf(&c.buf, "\tctx.RegisterBinder(%q, func(v string) { %s = v })\n", st.Name, st.Name)
			}
		}
	}
	if len(comp.States) > 0 {
		c.buf.WriteByte('\n')
	}

	for _, fl := range comp.Flows {
		if fl.Derived {
			fmt.Fprintf(&c.buf, "\t__flow_%s := (%s).Use(ctx)\n", fl.Name, fl.Expr)
			fmt.Fprintf(&c.buf, "\t%s := __flow_%s.Data\n", fl.Name, fl.Name)
			fmt.Fprintf(&c.buf, "\t_ = %s\n", fl.Name)
		} else {
			fmt.Fprintf(&c.buf, "\t%s := (%s).Use(ctx)\n", fl.Name, fl.Expr)
			fmt.Fprintf(&c.buf, "\t_ = %s\n", fl.Name)
		}
	}
	if len(comp.Flows) > 0 {
		c.buf.WriteByte('\n')
	}

	for _, d := range comp.Derived {
		if d.Type != "" {
			fmt.Fprintf(&c.buf, "\tvar %s %s = %s\n", d.Name, d.Type, d.Expr)
		} else {
			fmt.Fprintf(&c.buf, "\t%s := %s\n", d.Name, d.Expr)
		}
		fmt.Fprintf(&c.buf, "\t_ = %s\n", d.Name)
	}
	if len(comp.Derived) > 0 {
		c.buf.WriteByte('\n')
	}

	if handlerLogic != "" {
		rewritten, err := c.rewriteGoLogic(handlerLogic, comp)
		if err != nil {
			return err
		}
		c.buf.WriteString(rewritten)
		c.buf.WriteString("\n\n")
	}

	// Emit main render closure
	c.buf.WriteString("\tcomp.render = func(w io.Writer) error {\n")
	for _, fl := range comp.Flows {
		if fl.Derived {
			fmt.Fprintf(&c.buf, "\t\t__flow_%s.Sync()\n", fl.Name)
			fmt.Fprintf(&c.buf, "\t\t%s = __flow_%s.Data\n", fl.Name, fl.Name)
		} else {
			fmt.Fprintf(&c.buf, "\t\t%s.Sync()\n", fl.Name)
		}
	}
	for _, d := range comp.Derived {
		fmt.Fprintf(&c.buf, "\t\t%s = %s\n", d.Name, d.Expr)
	}
	if c.childCounter > 0 {
		c.buf.WriteString("\t\t__childSeq := 0\n")
		c.buf.WriteString("\t\t_ = __childSeq\n")
	}
	c.buf.Write(viewBuf.Bytes())
	c.buf.WriteString("\t\treturn nil\n")
	c.buf.WriteString("\t}\n")
	c.buf.WriteString("\treturn comp\n")
	c.buf.WriteString("}\n")
	return nil
}

func (c *compiler) collectCSS(comp *parser.Component) string {
	var parts []string
	// 1. Imported global .css files via `from "<alias>" use "<file>.css"`
	for _, full := range c.resolvedCSSFiles {
		if data, err := os.ReadFile(full); err == nil {
			if s := strings.TrimSpace(string(data)); s != "" {
				parts = append(parts, s)
			}
		}
	}
	// 2. Top-level @style(...) blocks
	for _, sb := range c.file.Styles {
		if sb.CSS != "" {
			parts = append(parts, sb.CSS)
		}
	}
	// 3. Component-level @style(...) blocks
	for _, sb := range comp.Styles {
		if sb.CSS != "" {
			parts = append(parts, sb.CSS)
		}
	}
	return strings.Join(parts, "\n\n")
}

// numericBindType returns "int", "int64" or "float64" for a state that `bind` should parse as a number:
// either an explicit numeric type (`state total int64 = 0`) or an untyped numeric initializer
// (`state qty = 1`, `state volume = 0.5`, `state offset = -2`, `state big = int64(7)`). Otherwise it returns "".
func numericBindType(st parser.StateDecl) string {
	switch t := strings.TrimSpace(st.Type); t {
	case "int", "int64", "float64":
		return t
	case "":
	default:
		return ""
	}
	expr, err := goparser.ParseExpr(strings.TrimSpace(st.Init))
	if err != nil {
		return ""
	}
	if u, ok := expr.(*ast.UnaryExpr); ok && (u.Op == token.SUB || u.Op == token.ADD) {
		expr = u.X
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.INT:
			return "int"
		case token.FLOAT:
			return "float64"
		}
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && len(e.Args) == 1 {
			switch id.Name {
			case "int", "int64", "float64":
				return id.Name
			}
		}
	}
	return ""
}

// splitLogicForStates separates initial server-loading statements (which state/derived initializers may reference)
// from handler closures and statements that reference reactive state/derived variables.
func splitLogicForStates(goLogic string, states []parser.StateDecl, derived []parser.DerivedDecl, flows []parser.FlowDecl) (string, string) {
	if (len(states) == 0 && len(derived) == 0 && len(flows) == 0) || strings.TrimSpace(goLogic) == "" {
		return goLogic, ""
	}

	reactiveNames := make(map[string]bool, len(states)+len(derived)+len(flows))
	for _, st := range states {
		reactiveNames[st.Name] = true
	}
	for _, d := range derived {
		reactiveNames[d.Name] = true
	}
	for _, fl := range flows {
		reactiveNames[fl.Name] = true
	}

	lines := strings.Split(goLogic, "\n")
	splitIdx := len(lines)
	braceDepth := 0

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Find the first top-level line that references any reactive variable or defines a closure using one.
		if braceDepth == 0 {
			if strings.Contains(trimmed, ":= func(") {
				if closureBlockReferencesAny(lines, i, reactiveNames) {
					splitIdx = i
					break
				}
			} else if referencesAnyIdent(trimmed, reactiveNames) {
				splitIdx = i
				break
			}
		}
		braceDepth += countNetBraces(line)
	}

	setup := strings.TrimSpace(strings.Join(lines[:splitIdx], "\n"))
	rest := strings.TrimSpace(strings.Join(lines[splitIdx:], "\n"))
	return setup, rest
}

func closureBlockReferencesAny(lines []string, start int, idents map[string]bool) bool {
	depth := 0
	for j := start; j < len(lines); j++ {
		if referencesAnyIdent(lines[j], idents) {
			return true
		}
		depth += countNetBraces(lines[j])
		if depth <= 0 {
			break
		}
	}
	return false
}

func referencesAnyIdent(line string, idents map[string]bool) bool {
	if strings.HasPrefix(line, "//") {
		return false
	}
	for name := range idents {
		idx := strings.Index(line, name)
		for idx != -1 {
			beforeOK := idx == 0 || !isIdentChar(line[idx-1])
			afterIdx := idx + len(name)
			afterOK := afterIdx == len(line) || !isIdentChar(line[afterIdx])
			if beforeOK && afterOK {
				return true
			}
			next := strings.Index(line[afterIdx:], name)
			if next == -1 {
				break
			}
			idx = afterIdx + next
		}
	}
	return false
}

func countNetBraces(line string) int {
	n := 0
	inStr := byte(0)
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inStr != 0 {
			if ch == '\\' && inStr != '`' {
				i++
				continue
			}
			if ch == inStr {
				inStr = 0
			}
			continue
		}
		if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			inStr = ch
			continue
		}
		if ch == '{' {
			n++
		} else if ch == '}' {
			n--
		}
	}
	return n
}

// rewriteGoLogic replaces `__gox_js_N__` and `return __gox_early_N__` placeholders with real Go code.
func (c *compiler) rewriteGoLogic(logic string, comp *parser.Component) (string, error) {
	out := logic

	// Replace @js(...) placeholders
	for _, js := range comp.JSCalls {
		if js.InlineClient {
			continue
		}
		placeholder := fmt.Sprintf("__gox_js_%d__", js.ID)
		if !strings.Contains(out, placeholder) {
			continue
		}
		varsMap := buildVarsMap(js.InjectedVars)
		var repl string
		if js.HasReturn {
			retType := js.ReturnType
			if retType == "" {
				retType = "any"
			}
			repl = fmt.Sprintf("goxrt.EvalJS[%s](ctx, %q, %s)", retType, js.Code, varsMap)
		} else {
			repl = fmt.Sprintf("ctx.ExecJS(%q, %s)", js.Code, varsMap)
		}
		out = strings.ReplaceAll(out, placeholder, repl)
	}

	// Replace early return JSX placeholders
	for _, er := range comp.EarlyReturns {
		placeholder := fmt.Sprintf("return __gox_early_%d__", er.ID)
		if !strings.Contains(out, placeholder) {
			continue
		}
		var erBuf bytes.Buffer
		erBuf.WriteString("comp.render = func(w io.Writer) error {\n")
		if err := c.emitView(&erBuf, er.View); err != nil {
			return "", err
		}
		erBuf.WriteString("return nil\n}\nreturn comp")
		out = strings.ReplaceAll(out, placeholder, erBuf.String())
	}

	return out, nil
}

func buildVarsMap(vars []string) string {
	if len(vars) == 0 {
		return "nil"
	}
	var parts []string
	for _, v := range vars {
		parts = append(parts, fmt.Sprintf("%q: %s", v, v))
	}
	return "map[string]any{" + strings.Join(parts, ", ") + "}"
}
