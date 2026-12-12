package vex

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/newoxanamerym/GoVex/internal/diag"
	"github.com/newoxanamerym/GoVex/internal/parser"
)

func (c *compiler) emitView(w *bytes.Buffer, node parser.Node) error {
	switch n := node.(type) {
	case *parser.ElementNode:
		return c.emitElement(w, n)
	case *parser.TextNode:
		fmt.Fprintf(w, "\t\tif _, err := io.WriteString(w, %q); err != nil { return err }\n", n.Text)
		return nil
	case *parser.ExprNode:
		expr := translateExpr(n.Expr)
		fmt.Fprintf(w, "\t\tif err := goxrt.WriteEscaped(w, %s); err != nil { return err }\n", expr)
		return nil
	case *parser.GoBlockNode:
		for _, seg := range n.Segments {
			if seg.Element != nil {
				if err := c.emitElement(w, seg.Element); err != nil {
					return err
				}
			} else if seg.Code != "" {
				w.WriteString(seg.Code)
				if !strings.HasSuffix(seg.Code, "\n") {
					w.WriteByte('\n')
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("vex: unsupported AST node %T", node)
	}
}

func (c *compiler) emitElement(w *bytes.Buffer, el *parser.ElementNode) error {
	if el.IsComponent {
		return c.emitChildComponent(w, el)
	}

	fmt.Fprintf(w, "\t\tif _, err := io.WriteString(w, %q); err != nil { return err }\n", "<"+el.Tag)

	var hasDynStyle bool
	var styleExpr string
	classExpr := `""`
	for _, attr := range el.Attrs {
		if attr.Name == "style" && attr.Kind == parser.AttrExpr {
			hasDynStyle = true
			styleExpr = translateExpr(attr.Value)
		}
	}
	if hasDynStyle {
		for _, attr := range el.Attrs {
			if attr.Name == "style" && attr.Kind == parser.AttrExpr {
				continue
			}
			if attr.Name == "class" {
				switch attr.Kind {
				case parser.AttrString:
					classExpr = fmt.Sprintf("%q", attr.Value)
					continue
				case parser.AttrExpr:
					classExpr = translateExpr(attr.Value)
					continue
				}
			}
			if err := c.emitAttr(w, attr); err != nil {
				return err
			}
		}
		fmt.Fprintf(w, "\t\tif err := goxrt.WriteClassAndStyle(w, ctx, %s, %s); err != nil { return err }\n", classExpr, styleExpr)
	} else {
		for _, attr := range el.Attrs {
			if err := c.emitAttr(w, attr); err != nil {
				return err
			}
		}
	}

	if el.SelfClosing {
		w.WriteString("\t\tif _, err := io.WriteString(w, \" />\"); err != nil { return err }\n")
		return nil
	}

	w.WriteString("\t\tif _, err := io.WriteString(w, \">\"); err != nil { return err }\n")
	for _, ch := range el.Children {
		if err := c.emitView(w, ch); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "\t\tif _, err := io.WriteString(w, %q); err != nil { return err }\n", "</"+el.Tag+">")
	return nil
}

// emitChildComponent renders a child GoX component tag like `<Header title="..." />`, `<ui.Header ... />`,
// or built-in `<router.Link>` / `<router.Outlet />` components.
func (c *compiler) emitChildComponent(w *bytes.Buffer, el *parser.ElementNode) error {
	if c.routerImportAlias != "" {
		if el.Tag == c.routerImportAlias+".Outlet" {
			c.usesRouter = true
			fmt.Fprintf(w, "\t\tif err := %s.NewOutlet(ctx).Render(w); err != nil { return err }\n", c.routerPkg())
			return nil
		}
		if el.Tag == c.routerImportAlias+".Link" {
			return c.emitRouterLink(w, el)
		}
	}

	ctor := ""
	var targetParams []parser.Param
	if mapped, ok := c.compSymbols[el.Tag]; ok {
		ctor = mapped
		targetParams = c.compParams[el.Tag]
	} else if dotIdx := strings.IndexByte(el.Tag, '.'); dotIdx != -1 {
		ns := el.Tag[:dotIdx]
		sym := el.Tag[dotIdx+1:]
		if modInfo, ok := c.nsModules[ns]; ok {
			compInfo, exists := modInfo.Components[sym]
			if !exists || !compInfo.Exported {
				var hints []string
				if exists && !compInfo.Exported {
					hints = append(hints, fmt.Sprintf("add \"export\" before \"component %s\" (%s:%d)", sym, filepath.Base(compInfo.File), compInfo.Line))
				}
				return diag.Diagnostic{
					File:     c.diagFile(),
					Line:     el.Line,
					Code:     "E031",
					Severity: diag.Error,
					Message:  fmt.Sprintf("%q is not exported by module %q", sym, ns),
					Hints:    hints,
				}
			}
			ctor = ns + ".New" + sym
			targetParams = compInfo.Params
		}
	}

	if ctor != "" {
		c.childCounter++
		c.usesFmt = true
		var propArgs []string
		attrByName := make(map[string]string)
		keyExpr := ""
		for _, attr := range el.Attrs {
			if attr.Name == "key" {
				if attr.Kind == parser.AttrString {
					keyExpr = fmt.Sprintf("%q", el.Tag+":"+attr.Value)
				} else if attr.Kind == parser.AttrExpr {
					keyExpr = fmt.Sprintf("fmt.Sprintf(%q, %s)", el.Tag+":%v", translateExpr(attr.Value))
				}
				continue
			}
			var expr string
			switch attr.Kind {
			case parser.AttrString:
				expr = fmt.Sprintf("%q", attr.Value)
			case parser.AttrExpr:
				expr = translateExpr(attr.Value)
			case parser.AttrBool:
				expr = "true"
			}
			propArgs = append(propArgs, expr)
			attrByName[attr.Name] = expr
		}
		if keyExpr == "" {
			w.WriteString("\t\t__childSeq++\n")
			keyExpr = fmt.Sprintf("fmt.Sprintf(%q, __childSeq)", el.Tag+":#%d")
		}
		allArgs := []string{"ctx"}
		if len(targetParams) > 0 {
			propIdx := 0
			for _, p := range targetParams {
				if isNavParamType(p.Type) {
					if explicit, ok := attrByName[p.Name]; ok {
						allArgs = append(allArgs, explicit)
						propIdx++
					} else {
						c.usesRouter = true
						allArgs = append(allArgs, c.routerPkg()+".Use(ctx)")
					}
					continue
				}
				if explicit, ok := attrByName[p.Name]; ok {
					allArgs = append(allArgs, explicit)
					propIdx++
				} else if propIdx < len(propArgs) {
					allArgs = append(allArgs, propArgs[propIdx])
					propIdx++
				}
			}
		} else {
			allArgs = append(allArgs, propArgs...)
		}
		sigExpr := "goxrt.PropsSig(" + strings.Join(propArgs, ", ") + ")"
		fmt.Fprintf(w, "\t\tif err := ctx.MountChild(%s, %s, func() goxrt.Component { return %s(%s) }).Render(w); err != nil { return err }\n",
			keyExpr, sigExpr, ctor, strings.Join(allArgs, ", "))
		return nil
	}

	fmt.Fprintf(w, "\t\tif _, err := io.WriteString(w, %q); err != nil { return err }\n", fmt.Sprintf(`<div data-gox-component=%q`, el.Tag))
	for _, attr := range el.Attrs {
		if err := c.emitAttr(w, attr); err != nil {
			return err
		}
	}
	w.WriteString("\t\tif _, err := io.WriteString(w, \">\"); err != nil { return err }\n")
	for _, ch := range el.Children {
		if err := c.emitView(w, ch); err != nil {
			return err
		}
	}
	w.WriteString("\t\tif _, err := io.WriteString(w, \"</div>\"); err != nil { return err }\n")
	return nil
}

func (c *compiler) emitAttr(w *bytes.Buffer, attr parser.Attr) error {
	switch attr.Kind {
	case parser.AttrBool:
		fmt.Fprintf(w, "\t\tif _, err := io.WriteString(w, %q); err != nil { return err }\n", " "+attr.Name)
		return nil

	case parser.AttrString:
		fmt.Fprintf(w, "\t\tif err := goxrt.WriteAttr(w, %q, %q); err != nil { return err }\n", attr.Name, attr.Value)
		return nil

	case parser.AttrJS:
		// Client-only event: e.g. onClick={@js(window.scrollTo(0, 0))} -> data-gox-js-click="window.scrollTo(0, 0)"
		eventName := strings.ToLower(strings.TrimPrefix(attr.Name, "on"))
		fmt.Fprintf(w, "\t\tif err := goxrt.WriteAttr(w, %q, %q); err != nil { return err }\n", "data-gox-js-"+eventName, attr.Value)
		return nil

	case parser.AttrExpr:
		// Two-way form binding: buffered `bind={input}` or live debounced `bind:live={search}` / `bind:live:300={search}`
		if isBind, isLive, debounceMs, err := parseBindAttr(attr.Name); isBind {
			if err != nil {
				return diag.Diagnostic{
					File:     c.diagFile(),
					Line:     attr.Line,
					Code:     "E000",
					Severity: diag.Error,
					Message:  err.Error(),
				}
			}
			varName := strings.TrimSpace(attr.Value)
			if c.stateNames[varName] {
				// Register the binder where the input is rendered, like event handlers, so a field hidden by
				// @go(if ...) has no active binder and crafted binds/recover payloads cannot set it.
				fmt.Fprintf(w, "\t\tctx.RegisterBinder(%q, %s)\n", varName, c.binderSetter(varName))
			}
			fmt.Fprintf(w, "\t\tif err := goxrt.WriteAttr(w, \"data-gox-bind\", %q); err != nil { return err }\n", varName)
			if isLive {
				fmt.Fprintf(w, "\t\tif err := goxrt.WriteAttr(w, \"data-gox-live\", %q); err != nil { return err }\n", strconv.Itoa(debounceMs))
			}
			if c.boolStates[varName] {
				fmt.Fprintf(w, "\t\tif %s { if _, err := io.WriteString(w, \" checked\"); err != nil { return err } }\n", varName)
			} else {
				fmt.Fprintf(w, "\t\tif err := goxrt.WriteAttr(w, \"value\", %s); err != nil { return err }\n", varName)
			}
			return nil
		}

		// Server-side event handler: onClick={...}, onSubmit={...}, onInput={...}, onChange={...}
		if strings.HasPrefix(attr.Name, "on") && len(attr.Name) > 2 && unicode.IsUpper(rune(attr.Name[2])) {
			c.evtCounter++
			eventName := strings.ToLower(strings.TrimPrefix(attr.Name, "on"))
			paramName, handlerCall := translateEventHandler(attr.Value)
			fmt.Fprintf(w, "\t\t__evtID_%d := ctx.NextEventID()\n", c.evtCounter)
			if paramName != "" {
				fmt.Fprintf(w, "\t\tctx.RegisterHandler(__evtID_%d, func(__args []any) { %s := \"\"; if len(__args) > 0 { if __v, ok := __args[0].(string); ok { %s = __v } }; %s })\n",
					c.evtCounter, paramName, paramName, handlerCall)
			} else {
				fmt.Fprintf(w, "\t\tctx.RegisterHandler(__evtID_%d, func(_ []any) { %s })\n", c.evtCounter, handlerCall)
			}
			fmt.Fprintf(w, "\t\tif err := goxrt.WriteAttr(w, %q, __evtID_%d); err != nil { return err }\n", "data-gox-on-"+eventName, c.evtCounter)
			return nil
		}

		// Regular dynamic attribute: e.g. class={item.Done ? "done" : ""}
		expr := translateExpr(attr.Value)
		fmt.Fprintf(w, "\t\tif err := goxrt.WriteAttr(w, %q, %s); err != nil { return err }\n", attr.Name, expr)
		return nil
	}
	return nil
}

const defaultLiveBindDebounceMs = 150

func parseBindAttr(name string) (isBind bool, isLive bool, debounceMs int, err error) {
	if name == "bind" {
		return true, false, 0, nil
	}
	if name == "bind:live" {
		return true, true, defaultLiveBindDebounceMs, nil
	}
	if strings.HasPrefix(name, "bind:live:") {
		rawMs := strings.TrimPrefix(name, "bind:live:")
		ms, parseErr := strconv.Atoi(rawMs)
		if parseErr != nil || ms < 0 {
			return true, true, 0, fmt.Errorf("invalid %s debounce duration %q: expected non-negative milliseconds", name, rawMs)
		}
		return true, true, ms, nil
	}
	return false, false, 0, nil
}
