package vex

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/newoxanamerym/GoVex/internal/diag"
	"github.com/newoxanamerym/GoVex/internal/parser"
)

// Lint inspects a parsed .gox AST for non-fatal warnings (such as W033: stale derived state,
// and W034-W038: HTML/router accessibility checks).
func Lint(file *parser.File, opts Options) diag.List {
	if file == nil {
		return nil
	}
	var warnings diag.List
	fileName := diagFileName(file, opts)
	a11y := a11yContext{routerAlias: detectRouterImportAlias(file)}
	a11y.collectLabelTargets(file)

	for _, comp := range file.Components {
		warnings = append(warnings, lintStaleDerived(comp, fileName)...)
		warnings = append(warnings, lintComponentA11y(comp, fileName, a11y)...)
	}

	return warnings
}

func lintStaleDerived(comp *parser.Component, fileName string) diag.List {
	if comp == nil || (len(comp.States) == 0 && len(comp.Derived) == 0 && len(comp.Flows) == 0) || comp.GoLogic == "" {
		return nil
	}

	reactiveNames := make(map[string]bool, len(comp.States)+len(comp.Derived)+len(comp.Flows))
	for _, st := range comp.States {
		reactiveNames[st.Name] = true
	}
	for _, d := range comp.Derived {
		reactiveNames[d.Name] = true
	}
	for _, fl := range comp.Flows {
		reactiveNames[fl.Name] = true
	}

	var warnings diag.List
	lines := strings.Split(comp.GoLogic, "\n")
	braceDepth := 0
	for i, line := range lines {
		if braceDepth == 0 {
			trimmed := strings.TrimSpace(line)
			if shouldCheckStaleDecl(trimmed) {
				if varName, rhs, ok := extractTopLevelVarDecl(trimmed); ok {
					cleanRHS := stripGoStringsAndComments(rhs)
					if referencesAnyIdent(cleanRHS, reactiveNames) {
						lineNum := comp.Line
						if comp.GoLogicLine > 0 {
							lineNum = comp.GoLogicLine + i
						}
						warnings = append(warnings, diag.Diagnostic{
							File:     fileName,
							Line:     lineNum,
							Code:     "W033",
							Severity: diag.Warning,
							Message:  fmt.Sprintf("variable %q reads reactive state during mount only and will not update on re-render", varName),
							Hints:    []string{fmt.Sprintf("use `derived %s = %s` to recompute automatically on every render", varName, strings.TrimSpace(rhs))},
						})
					}
				}
			}
		}
		braceDepth += countNetBraces(line)
	}
	return warnings
}

func detectRouterImportAlias(file *parser.File) string {
	for _, imp := range file.GoImports {
		if resolveBuiltinImport(imp.Path) == RouterImportPath {
			if imp.Alias != "" {
				return imp.Alias
			}
			return "router"
		}
	}
	return ""
}

// a11yContext carries file-wide facts that element-level accessibility checks need.
type a11yContext struct {
	routerAlias string
	// labelFor holds every static <label for="..."> target in the file.
	labelFor map[string]bool
	// dynamicLabelFor is true when some <label> has a for={expr} target.
	dynamicLabelFor bool
}

func (c *a11yContext) collectLabelTargets(file *parser.File) {
	var visit func(node parser.Node)
	visit = func(node parser.Node) {
		switch n := node.(type) {
		case *parser.ElementNode:
			if !n.IsComponent && strings.EqualFold(n.Tag, "label") {
				if forAttr, ok := findAttr(n, "for"); ok {
					switch forAttr.Kind {
					case parser.AttrString:
						if target := strings.TrimSpace(forAttr.Value); target != "" {
							if c.labelFor == nil {
								c.labelFor = make(map[string]bool)
							}
							c.labelFor[target] = true
						}
					case parser.AttrExpr:
						c.dynamicLabelFor = true
					}
				}
			}
			for _, child := range n.Children {
				visit(child)
			}
		case *parser.GoBlockNode:
			for _, seg := range n.Segments {
				if seg.Element != nil {
					visit(seg.Element)
				}
			}
		}
	}
	for _, comp := range file.Components {
		if comp == nil {
			continue
		}
		if comp.View != nil {
			visit(comp.View)
		}
		for _, er := range comp.EarlyReturns {
			if er.View != nil {
				visit(er.View)
			}
		}
	}
}

// labelledByID reports whether a <label for="..."> in the file can point at el's id.
// A dynamic id or a dynamic for target counts as a possible match, so it never warns.
func (c a11yContext) labelledByID(el *parser.ElementNode) bool {
	idAttr, ok := findAttr(el, "id")
	if !ok {
		return false
	}
	switch idAttr.Kind {
	case parser.AttrString:
		id := strings.TrimSpace(idAttr.Value)
		return id != "" && (c.labelFor[id] || c.dynamicLabelFor)
	case parser.AttrExpr:
		return len(c.labelFor) > 0 || c.dynamicLabelFor
	default:
		return false
	}
}

func lintComponentA11y(comp *parser.Component, fileName string, a11y a11yContext) diag.List {
	if comp == nil {
		return nil
	}
	var warnings diag.List
	var walk func(node parser.Node, fallbackLine int, inLabel bool)
	walk = func(node parser.Node, fallbackLine int, inLabel bool) {
		switch n := node.(type) {
		case *parser.ElementNode:
			warnings = append(warnings, lintElementA11y(n, fileName, fallbackLine, inLabel, a11y)...)
			nextFallback := fallbackLine
			if n.Line > 0 {
				nextFallback = n.Line
			}
			childInLabel := inLabel || (!n.IsComponent && strings.EqualFold(n.Tag, "label"))
			for _, child := range n.Children {
				walk(child, nextFallback, childInLabel)
			}
		case *parser.GoBlockNode:
			nextFallback := fallbackLine
			if n.Line > 0 {
				nextFallback = n.Line
			}
			for _, seg := range n.Segments {
				if seg.Element != nil {
					walk(seg.Element, nextFallback, inLabel)
				}
			}
		}
	}

	if comp.View != nil {
		walk(comp.View, comp.Line, false)
	}
	for _, er := range comp.EarlyReturns {
		if er.View != nil {
			erLine := er.Line
			if erLine <= 0 {
				erLine = comp.Line
			}
			walk(er.View, erLine, false)
		}
	}
	return warnings
}

func lintElementA11y(el *parser.ElementNode, fileName string, fallbackLine int, inLabel bool, a11y a11yContext) diag.List {
	routerAlias := a11y.routerAlias
	line := el.Line
	if line <= 0 {
		line = fallbackLine
	}
	if line <= 0 {
		line = 1
	}

	var warnings diag.List

	// W034: <img> requires alt (empty alt="" allowed for decorative images)
	if !el.IsComponent && strings.EqualFold(el.Tag, "img") {
		if !hasAttr(el, "alt") {
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W034",
				Severity: diag.Warning,
				Message:  "<img> element is missing an alt attribute",
				Hints:    []string{`add alt="description" for informative images or alt="" for decorative images`},
			})
		}
		return warnings
	}

	// W035: <button> requires explicit type ("button", "submit", or "reset")
	if !el.IsComponent && strings.EqualFold(el.Tag, "button") {
		typeAttr, hasType := findAttr(el, "type")
		if !hasType {
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W035",
				Severity: diag.Warning,
				Message:  "<button> element is missing an explicit type attribute",
				Hints:    []string{`add type="button", type="submit", or type="reset" to avoid unintended form submissions`},
			})
		} else if typeAttr.Kind == parser.AttrBool {
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W035",
				Severity: diag.Warning,
				Message:  "<button> element has an empty type attribute",
				Hints:    []string{`use type="button", type="submit", or type="reset"`},
			})
		} else if typeAttr.Kind == parser.AttrString {
			v := strings.ToLower(strings.TrimSpace(typeAttr.Value))
			if v != "button" && v != "submit" && v != "reset" {
				warnings = append(warnings, diag.Diagnostic{
					File:     fileName,
					Line:     line,
					Code:     "W035",
					Severity: diag.Warning,
					Message:  fmt.Sprintf("<button> element has invalid type attribute %q", typeAttr.Value),
					Hints:    []string{`use type="button", type="submit", or type="reset"`},
				})
			}
		}
		return warnings
	}

	// W036: <a> href/onClick checks
	if !el.IsComponent && strings.EqualFold(el.Tag, "a") {
		hrefAttr, hasHref := findAttr(el, "href")
		validHref := hasHref && isValidNavTarget(hrefAttr)
		hasClick := hasAttr(el, "onclick")
		hasAnchorID := hasAttr(el, "id") || hasAttr(el, "name")

		switch {
		case hasClick && !validHref:
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  "<a> element has a click handler without a valid href",
				Hints:    []string{`use <button type="button" onClick={...}> for actions, or provide a valid href URL`},
			})
		case !validHref && hasHref:
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  "<a> element has an empty or non-navigational href",
				Hints:    []string{`provide a valid href URL, or use <button type="button"> for non-navigational actions`},
			})
		case !validHref && hasAttr(el, "to"):
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  "<a> element is missing an href attribute (found to instead)",
				Hints:    []string{`use href="..." on <a> or switch to <router.Link to="...">`},
			})
		case !validHref && !hasAnchorID:
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  "<a> element is missing an href attribute",
				Hints:    []string{`add a valid href URL, or use <button type="button"> for non-navigational actions`},
			})
		}
		return warnings
	}

	// W037: form fields need an accessible name
	if !el.IsComponent && isFormFieldTag(el.Tag) {
		if needsAccessibleName(el) && !inLabel && !hasAccessibleNameAttr(el) && !a11y.labelledByID(el) {
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W037",
				Severity: diag.Warning,
				Message:  fmt.Sprintf("<%s> element has no accessible name", strings.ToLower(el.Tag)),
				Hints:    []string{`wrap it in <label>, point a <label for="..."> at its id, or add aria-label, aria-labelledby, or title`},
			})
		}
		return warnings
	}

	// W038: clickable <div>/<span> needs a role and tabindex
	if !el.IsComponent && (strings.EqualFold(el.Tag, "div") || strings.EqualFold(el.Tag, "span")) && hasAttr(el, "onclick") {
		hasRole := hasInteractiveRole(el)
		hasTabIndex := hasValidTabIndex(el)
		var missing string
		switch {
		case !hasRole && !hasTabIndex:
			missing = "a role or tabindex"
		case !hasRole:
			missing = "an interactive role"
		case !hasTabIndex:
			missing = "a tabindex"
		}
		if missing != "" {
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W038",
				Severity: diag.Warning,
				Message:  fmt.Sprintf("<%s> element has an onClick handler without %s", strings.ToLower(el.Tag), missing),
				Hints:    []string{`use <button type="button" onClick={...}>, or add role="button" and tabindex="0" so keyboard and screen reader users can reach it`},
			})
		}
		return warnings
	}

	// W036: <router.Link> to/onClick checks
	if isRouterLinkTag(el.Tag, routerAlias) {
		toAttr, hasTo := findAttr(el, "to")
		validTo := hasTo && isValidNavTarget(toAttr)
		hasClick := hasAttr(el, "onclick")

		switch {
		case !validTo && hasClick:
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  fmt.Sprintf("<%s> has a click handler without a valid to attribute", el.Tag),
				Hints:    []string{`use <button type="button" onClick={...}> for actions, or provide a valid to="/path" destination`},
			})
		case !validTo && hasAttr(el, "href"):
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  fmt.Sprintf("<%s> is missing a valid to attribute (found href instead)", el.Tag),
				Hints:    []string{`replace href="..." with to="..." on <router.Link>`},
			})
		case !validTo:
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  fmt.Sprintf("<%s> is missing a valid to attribute", el.Tag),
				Hints:    []string{`provide a destination path such as to="/about"`},
			})
		case hasClick:
			warnings = append(warnings, diag.Diagnostic{
				File:     fileName,
				Line:     line,
				Code:     "W036",
				Severity: diag.Warning,
				Message:  fmt.Sprintf("<%s> ignores onClick handlers because navigation is driven by to", el.Tag),
				Hints:    []string{`remove onClick from <router.Link>, or use <button type="button" onClick={...}> with nav.Go(...) for interactive actions`},
			})
		}
	}

	return warnings
}

func findAttr(el *parser.ElementNode, name string) (parser.Attr, bool) {
	for _, a := range el.Attrs {
		if strings.EqualFold(a.Name, name) {
			return a, true
		}
	}
	return parser.Attr{}, false
}

func hasAttr(el *parser.ElementNode, name string) bool {
	_, ok := findAttr(el, name)
	return ok
}

// hasNonEmptyAttr reports whether el has the attribute with a non-blank string or any expression value.
func hasNonEmptyAttr(el *parser.ElementNode, name string) bool {
	attr, ok := findAttr(el, name)
	if !ok {
		return false
	}
	switch attr.Kind {
	case parser.AttrString:
		return strings.TrimSpace(attr.Value) != ""
	case parser.AttrExpr, parser.AttrJS:
		return true
	default:
		return false
	}
}

func isFormFieldTag(tag string) bool {
	return strings.EqualFold(tag, "input") || strings.EqualFold(tag, "select") || strings.EqualFold(tag, "textarea")
}

// needsAccessibleName reports whether a form field needs a label. Hidden inputs are not
// rendered, button-like inputs take their name from value/alt, and a dynamic type is unknown.
func needsAccessibleName(el *parser.ElementNode) bool {
	if !strings.EqualFold(el.Tag, "input") {
		return true
	}
	typeAttr, ok := findAttr(el, "type")
	if !ok {
		return true
	}
	switch typeAttr.Kind {
	case parser.AttrString:
		switch strings.ToLower(strings.TrimSpace(typeAttr.Value)) {
		case "hidden", "submit", "reset", "button", "image":
			return false
		}
		return true
	case parser.AttrBool:
		return true
	default:
		return false
	}
}

func hasAccessibleNameAttr(el *parser.ElementNode) bool {
	return hasNonEmptyAttr(el, "aria-label") || hasNonEmptyAttr(el, "aria-labelledby") || hasNonEmptyAttr(el, "title")
}

func hasInteractiveRole(el *parser.ElementNode) bool {
	if !hasNonEmptyAttr(el, "role") {
		return false
	}
	role, _ := findAttr(el, "role")
	if role.Kind != parser.AttrString {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(role.Value)) {
	case "presentation", "none":
		return false
	}
	return true
}

func hasValidTabIndex(el *parser.ElementNode) bool {
	attr, ok := findAttr(el, "tabindex")
	if !ok {
		return false
	}
	switch attr.Kind {
	case parser.AttrString:
		_, err := strconv.Atoi(strings.TrimSpace(attr.Value))
		return err == nil
	case parser.AttrExpr, parser.AttrJS:
		return true
	default:
		return false
	}
}

func isValidNavTarget(attr parser.Attr) bool {
	switch attr.Kind {
	case parser.AttrExpr:
		return true
	case parser.AttrString:
		v := strings.TrimSpace(attr.Value)
		if v == "" || v == "#" {
			return false
		}
		return !strings.HasPrefix(strings.ToLower(v), "javascript:")
	default:
		return false
	}
}

func isRouterLinkTag(tag, routerAlias string) bool {
	if tag == "router.Link" {
		return true
	}
	return routerAlias != "" && tag == routerAlias+".Link"
}

func diagFileName(file *parser.File, opts Options) string {
	if opts.SourceFile != "" {
		return filepath.Base(opts.SourceFile)
	}
	return file.Module + ".gox"
}

func shouldCheckStaleDecl(trimmed string) bool {
	if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
		return false
	}
	for _, kw := range []string{"if ", "for ", "switch ", "select ", "return", "type ", "const ", "func ", "defer ", "go "} {
		if strings.HasPrefix(trimmed, kw) {
			return false
		}
	}
	return true
}

func extractTopLevelVarDecl(trimmed string) (string, string, bool) {
	if strings.HasPrefix(trimmed, "var ") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "var "))
		eqIdx := strings.IndexByte(rest, '=')
		if eqIdx == -1 {
			return "", "", false
		}
		lhs := strings.TrimSpace(rest[:eqIdx])
		if strings.Contains(lhs, ",") {
			return "", "", false
		}
		fields := strings.Fields(lhs)
		if len(fields) == 0 || !isPlainIdent(fields[0]) {
			return "", "", false
		}
		rhs := strings.TrimSpace(rest[eqIdx+1:])
		if rhs == "" || strings.HasPrefix(rhs, "func(") || strings.HasPrefix(rhs, "func ") {
			return "", "", false
		}
		return fields[0], rhs, true
	}

	if idx := strings.Index(trimmed, ":="); idx != -1 {
		lhs := strings.TrimSpace(trimmed[:idx])
		if !isPlainIdent(lhs) {
			return "", "", false
		}
		rhs := strings.TrimSpace(trimmed[idx+2:])
		if rhs == "" || strings.HasPrefix(rhs, "func(") || strings.HasPrefix(rhs, "func ") {
			return "", "", false
		}
		return lhs, rhs, true
	}

	return "", "", false
}

func isPlainIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if i == 0 && unicode.IsDigit(rune(ch)) {
			return false
		}
		if !isIdentChar(ch) {
			return false
		}
	}
	return true
}

func stripGoStringsAndComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inStr := byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr != 0 {
			if ch == '\\' && inStr != '`' {
				i++
				continue
			}
			if ch == inStr {
				inStr = 0
				b.WriteByte(' ')
			}
			continue
		}
		if ch == '/' && i+1 < len(s) && s[i+1] == '/' {
			break
		}
		if ch == '"' || ch == '\'' || ch == '`' {
			inStr = ch
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}
