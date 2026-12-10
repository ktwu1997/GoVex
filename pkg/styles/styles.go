package styles

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Keyframes defines a named CSS @keyframes animation rule.
// Steps maps keyframe selectors (e.g. "from", "to", "0%", "50%", "100%") to Style declarations.
type Keyframes struct {
	Name  string
	Steps map[string]Style
}

// DefineKeyframes creates a named CSS @keyframes rule from step styles.
func DefineKeyframes(name string, steps map[string]Style) Keyframes {
	return Keyframes{Name: name, Steps: steps}
}

// CSS serializes Keyframes into a deterministic `@keyframes <name>{...}` rule.
// Returns "" when Name is empty or no step produces declarations.
func (k Keyframes) CSS() string {
	name := strings.TrimSpace(k.Name)
	if !isSafeCSSIdent(name) || len(k.Steps) == 0 {
		return ""
	}
	selectors := make([]string, 0, len(k.Steps))
	for sel := range k.Steps {
		if isSafeKeyframeSelector(sel) {
			selectors = append(selectors, sel)
		}
	}
	sort.Slice(selectors, func(i, j int) bool {
		pi, oki := keyframeStepPercent(selectors[i])
		pj, okj := keyframeStepPercent(selectors[j])
		if oki && okj && pi != pj {
			return pi < pj
		}
		if oki != okj {
			return oki
		}
		return selectors[i] < selectors[j]
	})

	var body strings.Builder
	for _, sel := range selectors {
		decl := k.Steps[sel].CSS()
		if decl == "" {
			continue
		}
		body.WriteString(strings.TrimSpace(sel))
		body.WriteByte('{')
		body.WriteString(decl)
		body.WriteByte('}')
	}
	if body.Len() == 0 {
		return ""
	}
	return "@keyframes " + name + "{" + body.String() + "}\n"
}

func keyframeStepPercent(sel string) (float64, bool) {
	s := strings.TrimSpace(strings.ToLower(sel))
	switch s {
	case "from":
		return 0, true
	case "to":
		return 100, true
	}
	if strings.HasSuffix(s, "%") {
		if v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "%")), 64); err == nil {
			return v, true
		}
	}
	return 0, false
}

// ReducedMotionNone returns a Style override disabling animations and transitions
// for use in Style.ReducedMotion.
func ReducedMotionNone() *Style {
	return &Style{
		Extra: map[string]string{
			"animation":  "none !important",
			"transition": "none !important",
		},
	}
}

// Style provides a Flutter-inspired typed styling struct in pure Go.
// It implements fmt.Stringer so it can be passed directly to JSX `style={myStyle}`.
type Style struct {
	Display        string
	FlexDirection  string
	JustifyContent string
	AlignItems     string
	FlexWrap       string
	Gap            string
	Flex           string
	GridCols       string

	Width     string
	Height    string
	MinWidth  string
	MaxWidth  string
	MinHeight string
	MaxHeight string

	// Positioning, stacking and box model.
	Position  string
	Inset     string
	Top       string
	Right     string
	Bottom    string
	Left      string
	ZIndex    string
	Overflow  string
	BoxSizing string

	Margin  string
	Padding string

	Bg         string
	Color      string
	Border     string
	Radius     string
	Shadow     string
	Opacity    string
	Cursor     string
	Transform  string
	Transition string
	Animation  string

	FontFamily string
	FontSize   string
	FontWeight string
	TextAlign  string
	LineHeight string

	ContainerType string
	ContainerName string

	// Responsive mobile-first breakpoints (@media min-width: 640px, 768px, 1024px, 1280px).
	Sm *Style
	Md *Style
	Lg *Style
	Xl *Style

	// Interactive pseudo-states, accessibility, and dark mode.
	Hover         *Style
	Focus         *Style
	Active        *Style
	Dark          *Style
	ReducedMotion *Style

	// Keyframes attaches named CSS @keyframes rules required by this style.
	Keyframes []Keyframes

	// Container holds native CSS container queries keyed by min-width (e.g. "480px" or "card 480px").
	Container map[string]*Style

	// Extra allows any raw CSS property not yet covered by a typed field.
	Extra map[string]string
}

// String serializes Style into an inline CSS string (implements fmt.Stringer).
func (s Style) String() string {
	return s.CSS()
}

// CSS builds the inline CSS declaration string (e.g. "background:#fff;padding:16px;").
func (s Style) CSS() string {
	var b strings.Builder
	writeProp := func(k, v string) {
		if v == "" || !isSafeCSSPropName(k) || !isSafeCSSValue(v) {
			return
		}
		b.WriteString(k)
		b.WriteByte(':')
		b.WriteString(v)
		b.WriteByte(';')
	}

	writeProp("display", s.Display)
	writeProp("flex-direction", s.FlexDirection)
	writeProp("justify-content", s.JustifyContent)
	writeProp("align-items", s.AlignItems)
	writeProp("flex-wrap", s.FlexWrap)
	writeProp("gap", s.Gap)
	writeProp("flex", s.Flex)
	writeProp("grid-template-columns", s.GridCols)

	writeProp("width", s.Width)
	writeProp("height", s.Height)
	writeProp("min-width", s.MinWidth)
	writeProp("max-width", s.MaxWidth)
	writeProp("min-height", s.MinHeight)
	writeProp("max-height", s.MaxHeight)

	writeProp("position", s.Position)
	writeProp("inset", s.Inset)
	writeProp("top", s.Top)
	writeProp("right", s.Right)
	writeProp("bottom", s.Bottom)
	writeProp("left", s.Left)
	writeProp("z-index", s.ZIndex)
	writeProp("overflow", s.Overflow)
	writeProp("box-sizing", s.BoxSizing)

	writeProp("margin", s.Margin)
	writeProp("padding", s.Padding)

	writeProp("background", s.Bg)
	writeProp("color", s.Color)
	writeProp("border", s.Border)
	writeProp("border-radius", s.Radius)
	writeProp("box-shadow", s.Shadow)
	writeProp("opacity", s.Opacity)
	writeProp("cursor", s.Cursor)
	writeProp("transform", s.Transform)
	writeProp("transition", s.Transition)
	writeProp("animation", s.Animation)

	writeProp("font-family", s.FontFamily)
	writeProp("font-size", s.FontSize)
	writeProp("font-weight", s.FontWeight)
	writeProp("text-align", s.TextAlign)
	writeProp("line-height", s.LineHeight)
	writeProp("container-type", s.ContainerType)
	writeProp("container-name", s.ContainerName)

	if len(s.Extra) > 0 {
		keys := make([]string, 0, len(s.Extra))
		for k := range s.Extra {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			writeProp(k, s.Extra[k])
		}
	}
	return b.String()
}

// HasRules reports whether the style defines responsive breakpoints, pseudo-states,
// dark-mode overrides, reduced-motion rules, container queries, or keyframes requiring stylesheet injection.
func (s Style) HasRules() bool {
	return s.Sm != nil || s.Md != nil || s.Lg != nil || s.Xl != nil ||
		s.Hover != nil || s.Focus != nil || s.Active != nil || s.Dark != nil ||
		s.ReducedMotion != nil || len(s.Container) > 0 || len(s.Keyframes) > 0
}

// CompileClass compiles responsive, pseudo-state, dark-mode, and container rules into
// a deterministic CSS class name (gx-xxxxxxxx) and stylesheet block.
// Returns ("", "") when HasRules() is false or no declarations are produced.
func (s Style) CompileClass() (string, string) {
	if !s.HasRules() {
		return "", ""
	}
	const ph = "%CLS%"
	var rules strings.Builder
	writeRule := func(selector, decl string) {
		if decl == "" {
			return
		}
		rules.WriteString(selector)
		rules.WriteByte('{')
		rules.WriteString(decl)
		rules.WriteString("}\n")
	}
	writeMedia := func(minWidth string, sub *Style) {
		if sub == nil {
			return
		}
		decl := sub.CSS()
		if decl == "" {
			return
		}
		rules.WriteString("@media (min-width: ")
		rules.WriteString(minWidth)
		rules.WriteString("){.")
		rules.WriteString(ph)
		rules.WriteByte('{')
		rules.WriteString(decl)
		rules.WriteString("}}\n")
	}

	writeRule("."+ph, s.CSS())
	if s.Hover != nil {
		writeRule("."+ph+":hover", s.Hover.CSS())
	}
	if s.Focus != nil {
		writeRule("."+ph+":focus", s.Focus.CSS())
	}
	if s.Active != nil {
		writeRule("."+ph+":active", s.Active.CSS())
	}
	if s.Dark != nil {
		writeRule("body.dark ."+ph, s.Dark.CSS())
	}

	writeMedia("640px", s.Sm)
	writeMedia("768px", s.Md)
	writeMedia("1024px", s.Lg)
	writeMedia("1280px", s.Xl)

	if len(s.Container) > 0 {
		keys := make([]string, 0, len(s.Container))
		for k := range s.Container {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sub := s.Container[k]
			if sub == nil {
				continue
			}
			decl := sub.CSS()
			if decl == "" {
				continue
			}
			query := formatContainerQuery(k)
			if !isSafeContainerQuery(query) {
				continue
			}
			rules.WriteString("@container ")
			rules.WriteString(query)
			rules.WriteString("{.")
			rules.WriteString(ph)
			rules.WriteByte('{')
			rules.WriteString(decl)
			rules.WriteString("}}\n")
		}
	}

	if s.ReducedMotion != nil {
		if decl := s.ReducedMotion.CSS(); decl != "" {
			rules.WriteString("@media (prefers-reduced-motion: reduce){.")
			rules.WriteString(ph)
			rules.WriteByte('{')
			rules.WriteString(decl)
			rules.WriteString("}}\n")
		}
	}

	raw := rules.String()
	if raw == "" {
		return "", ""
	}
	sum := sha256.Sum256([]byte(raw))
	cls := fmt.Sprintf("gx-%x", sum[:4])
	return cls, strings.ReplaceAll(raw, ph, cls)
}

// CompileAtRules compiles attached @keyframes rules into deduplicated (key, css) pairs.
func (s Style) CompileAtRules() (keys []string, rules []string) {
	if len(s.Keyframes) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(s.Keyframes))
	for _, kf := range s.Keyframes {
		name := strings.TrimSpace(kf.Name)
		if name == "" || seen[name] {
			continue
		}
		css := kf.CSS()
		if css == "" {
			continue
		}
		seen[name] = true
		keys = append(keys, "@keyframes "+name)
		rules = append(rules, css)
	}
	return keys, rules
}

func formatContainerQuery(key string) string {
	k := strings.TrimSpace(key)
	if strings.Contains(k, "(") {
		return k
	}
	if name, cond, ok := strings.Cut(k, " "); ok {
		return strings.TrimSpace(name) + " (min-width: " + strings.TrimSpace(cond) + ")"
	}
	return "(min-width: " + k + ")"
}

func isSafeCSSPropName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '-' {
			return false
		}
	}
	return true
}

func isSafeCSSIdent(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func isSafeKeyframeSelector(sel string) bool {
	s := strings.TrimSpace(sel)
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '.' && c != '%' && c != ',' && c != ' ' {
			return false
		}
	}
	return true
}

func isSafeCSSValue(val string) bool {
	if val == "" || strings.Contains(strings.ToLower(val), "</style") {
		return false
	}
	parenDepth := 0
	for i := 0; i < len(val); i++ {
		c := val[i]
		switch c {
		case 0, '\r', '\n', '{', '}':
			return false
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case ';':
			if parenDepth == 0 {
				return false
			}
		}
	}
	return true
}

func isSafeContainerQuery(q string) bool {
	if q == "" {
		return false
	}
	for i := 0; i < len(q); i++ {
		switch q[i] {
		case 0, '\r', '\n', '{', '}', ';', '<', '>':
			return false
		}
	}
	return true
}

// Merge returns a new Style combining s with non-empty fields from override (Flutter copyWith-style).
func (s Style) Merge(override Style) Style {
	pick := func(a, b string) string {
		if b != "" {
			return b
		}
		return a
	}
	out := Style{
		Display:        pick(s.Display, override.Display),
		FlexDirection:  pick(s.FlexDirection, override.FlexDirection),
		JustifyContent: pick(s.JustifyContent, override.JustifyContent),
		AlignItems:     pick(s.AlignItems, override.AlignItems),
		FlexWrap:       pick(s.FlexWrap, override.FlexWrap),
		Gap:            pick(s.Gap, override.Gap),
		Flex:           pick(s.Flex, override.Flex),
		GridCols:       pick(s.GridCols, override.GridCols),
		Width:          pick(s.Width, override.Width),
		Height:         pick(s.Height, override.Height),
		MinWidth:       pick(s.MinWidth, override.MinWidth),
		MaxWidth:       pick(s.MaxWidth, override.MaxWidth),
		MinHeight:      pick(s.MinHeight, override.MinHeight),
		MaxHeight:      pick(s.MaxHeight, override.MaxHeight),
		Position:       pick(s.Position, override.Position),
		Inset:          pick(s.Inset, override.Inset),
		Top:            pick(s.Top, override.Top),
		Right:          pick(s.Right, override.Right),
		Bottom:         pick(s.Bottom, override.Bottom),
		Left:           pick(s.Left, override.Left),
		ZIndex:         pick(s.ZIndex, override.ZIndex),
		Overflow:       pick(s.Overflow, override.Overflow),
		BoxSizing:      pick(s.BoxSizing, override.BoxSizing),
		Margin:         pick(s.Margin, override.Margin),
		Padding:        pick(s.Padding, override.Padding),
		Bg:             pick(s.Bg, override.Bg),
		Color:          pick(s.Color, override.Color),
		Border:         pick(s.Border, override.Border),
		Radius:         pick(s.Radius, override.Radius),
		Shadow:         pick(s.Shadow, override.Shadow),
		Opacity:        pick(s.Opacity, override.Opacity),
		Cursor:         pick(s.Cursor, override.Cursor),
		Transform:      pick(s.Transform, override.Transform),
		Transition:     pick(s.Transition, override.Transition),
		Animation:      pick(s.Animation, override.Animation),
		FontFamily:     pick(s.FontFamily, override.FontFamily),
		FontSize:       pick(s.FontSize, override.FontSize),
		FontWeight:     pick(s.FontWeight, override.FontWeight),
		TextAlign:      pick(s.TextAlign, override.TextAlign),
		LineHeight:     pick(s.LineHeight, override.LineHeight),
		ContainerType:  pick(s.ContainerType, override.ContainerType),
		ContainerName:  pick(s.ContainerName, override.ContainerName),
		Sm:             mergeStylePtr(s.Sm, override.Sm),
		Md:             mergeStylePtr(s.Md, override.Md),
		Lg:             mergeStylePtr(s.Lg, override.Lg),
		Xl:             mergeStylePtr(s.Xl, override.Xl),
		Hover:          mergeStylePtr(s.Hover, override.Hover),
		Focus:          mergeStylePtr(s.Focus, override.Focus),
		Active:         mergeStylePtr(s.Active, override.Active),
		Dark:           mergeStylePtr(s.Dark, override.Dark),
		ReducedMotion:  mergeStylePtr(s.ReducedMotion, override.ReducedMotion),
	}
	if len(s.Keyframes) > 0 || len(override.Keyframes) > 0 {
		out.Keyframes = mergeKeyframes(s.Keyframes, override.Keyframes)
	}
	if len(s.Container) > 0 || len(override.Container) > 0 {
		out.Container = make(map[string]*Style, len(s.Container)+len(override.Container))
		for k, v := range s.Container {
			out.Container[k] = mergeStylePtr(v, nil)
		}
		for k, v := range override.Container {
			out.Container[k] = mergeStylePtr(out.Container[k], v)
		}
	}
	if len(s.Extra) > 0 || len(override.Extra) > 0 {
		out.Extra = make(map[string]string, len(s.Extra)+len(override.Extra))
		for k, v := range s.Extra {
			out.Extra[k] = v
		}
		for k, v := range override.Extra {
			out.Extra[k] = v
		}
	}
	return out
}

func mergeStylePtr(a, b *Style) *Style {
	if a == nil && b == nil {
		return nil
	}
	if a == nil {
		cp := b.Merge(Style{})
		return &cp
	}
	if b == nil {
		cp := a.Merge(Style{})
		return &cp
	}
	cp := a.Merge(*b)
	return &cp
}

func mergeKeyframes(base, override []Keyframes) []Keyframes {
	merged := make([]Keyframes, 0, len(base)+len(override))
	idxByName := make(map[string]int, len(base)+len(override))
	add := func(kf Keyframes) {
		var stepsCopy map[string]Style
		if len(kf.Steps) > 0 {
			stepsCopy = make(map[string]Style, len(kf.Steps))
			for k, v := range kf.Steps {
				stepsCopy[k] = v.Merge(Style{})
			}
		}
		cp := Keyframes{Name: kf.Name, Steps: stepsCopy}
		if idx, exists := idxByName[kf.Name]; exists {
			merged[idx] = cp
			return
		}
		idxByName[kf.Name] = len(merged)
		merged = append(merged, cp)
	}
	for _, kf := range base {
		add(kf)
	}
	for _, kf := range override {
		add(kf)
	}
	return merged
}

// Responsive layout & typography helpers (100% native CSS, zero JS).

// Fluid builds a native CSS clamp(min, preferred, max) expression for fluid sizing/typography.
func Fluid(min, preferred, max string) string {
	return fmt.Sprintf("clamp(%s, %s, %s)", min, preferred, max)
}

// AutoGrid creates an intrinsic responsive grid using repeat(auto-fit, minmax(minColWidth, 1fr)).
func AutoGrid(minColWidth, gap string) Style {
	return Style{
		Display:  "grid",
		GridCols: fmt.Sprintf("repeat(auto-fit, minmax(%s, 1fr))", minColWidth),
		Gap:      gap,
	}
}

// Row creates a wrapping horizontal flex container.
func Row(gap string) Style {
	return Style{
		Display:       "flex",
		FlexDirection: "row",
		FlexWrap:      "wrap",
		Gap:           gap,
	}
}

// Col creates a vertical flex container.
func Col(gap string) Style {
	return Style{
		Display:       "flex",
		FlexDirection: "column",
		Gap:           gap,
	}
}

// Stack creates a mobile-first flex container that stacks vertically by default
// and switches to a horizontal row at the given breakpoint ("sm", "md", "lg", "xl"; default "md").
func Stack(gap string, fromBreakpoint ...string) Style {
	bp := "md"
	if len(fromBreakpoint) > 0 && fromBreakpoint[0] != "" {
		bp = strings.ToLower(fromBreakpoint[0])
	}
	row := &Style{FlexDirection: "row"}
	st := Style{
		Display:       "flex",
		FlexDirection: "column",
		Gap:           gap,
	}
	switch bp {
	case "sm":
		st.Sm = row
	case "lg":
		st.Lg = row
	case "xl":
		st.Xl = row
	default:
		st.Md = row
	}
	return st
}

// ContainerBox enables CSS inline-size container queries on an element.
func ContainerBox(name ...string) Style {
	var cname string
	if len(name) > 0 {
		cname = strings.TrimSpace(name[0])
	}
	return Style{
		ContainerType: "inline-size",
		ContainerName: cname,
	}
}

// Unit helpers (Flutter EdgeInsets-inspired)
func Px(n int) string         { return fmt.Sprintf("%dpx", n) }
func Rem(n float64) string    { return fmt.Sprintf("%grem", n) }
func Pct(n float64) string    { return fmt.Sprintf("%g%%", n) }
func EdgeAll(v string) string { return v }
func EdgeXY(vertical, horizontal string) string {
	return vertical + " " + horizontal
}
func Border(widthPx int, color string) string {
	return fmt.Sprintf("%dpx solid %s", widthPx, color)
}

// Colors provides a clean default palette for quick prototyping.
var Colors = struct {
	White    string
	Black    string
	Gray50   string
	Gray100  string
	Gray200  string
	Gray700  string
	Gray900  string
	Blue500  string
	Blue600  string
	Green600 string
	Red600   string
}{
	White:    "#ffffff",
	Black:    "#000000",
	Gray50:   "#f9fafb",
	Gray100:  "#f3f4f6",
	Gray200:  "#e5e7eb",
	Gray700:  "#374151",
	Gray900:  "#111827",
	Blue500:  "#3b82f6",
	Blue600:  "#2563eb",
	Green600: "#16a34a",
	Red600:   "#dc2626",
}
