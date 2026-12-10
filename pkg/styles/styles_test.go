package styles

import (
	"strings"
	"testing"
)

func TestStyleCSSAndMerge(t *testing.T) {
	base := Style{
		Bg:      Colors.White,
		Padding: EdgeAll(Px(16)),
		Radius:  Px(12),
		Border:  Border(1, Colors.Gray200),
	}

	got := base.CSS()
	for _, want := range []string{"background:#ffffff;", "padding:16px;", "border-radius:12px;", "border:1px solid #e5e7eb;"} {
		if !strings.Contains(got, want) {
			t.Errorf("CSS() = %q, missing %q", got, want)
		}
	}

	danger := base.Merge(Style{Bg: Colors.Red600, Color: Colors.White})
	if !strings.Contains(danger.CSS(), "background:#dc2626;") || !strings.Contains(danger.CSS(), "padding:16px;") {
		t.Errorf("Merge() = %q, unexpected output", danger.CSS())
	}
}

func TestResponsiveStyleCompileClass(t *testing.T) {
	plain := Style{Bg: Colors.White, Padding: Px(12)}
	if plain.HasRules() {
		t.Fatalf("expected plain style HasRules() = false")
	}
	if cls, css := plain.CompileClass(); cls != "" || css != "" {
		t.Fatalf("expected plain CompileClass() empty, got cls=%q css=%q", cls, css)
	}

	responsive := Style{
		Padding: Px(12),
		Color:   Colors.Gray900,
		Hover:   &Style{Bg: Colors.Gray100},
		Focus:   &Style{Border: Border(2, Colors.Blue500)},
		Dark:    &Style{Bg: Colors.Gray900, Color: Colors.White},
		Md:      &Style{Padding: Px(24), GridCols: "repeat(2, 1fr)"},
		Lg:      &Style{GridCols: "repeat(3, 1fr)"},
		Container: map[string]*Style{
			"480px": {FlexDirection: "row"},
		},
	}

	if !responsive.HasRules() {
		t.Fatalf("expected responsive style HasRules() = true")
	}

	cls1, css1 := responsive.CompileClass()
	cls2, css2 := responsive.CompileClass()
	if !strings.HasPrefix(cls1, "gx-") || len(cls1) != 11 {
		t.Fatalf("unexpected class name %q", cls1)
	}
	if cls1 != cls2 || css1 != css2 {
		t.Fatalf("CompileClass() is not deterministic")
	}

	for _, want := range []string{
		"." + cls1 + "{",
		"padding:12px;",
		"." + cls1 + ":hover{background:#f3f4f6;}",
		"." + cls1 + ":focus{border:2px solid #3b82f6;}",
		"body.dark ." + cls1 + "{background:#111827;color:#ffffff;}",
		"@media (min-width: 768px){." + cls1 + "{grid-template-columns:repeat(2, 1fr);padding:24px;}}",
		"@media (min-width: 1024px){." + cls1 + "{grid-template-columns:repeat(3, 1fr);}}",
		"@container (min-width: 480px){." + cls1 + "{flex-direction:row;}}",
	} {
		if !strings.Contains(css1, want) {
			t.Errorf("compiled CSS missing %q\nGot:\n%s", want, css1)
		}
	}

	merged := responsive.Merge(Style{
		Md: &Style{Padding: Px(32)},
	})
	_, mergedCSS := merged.CompileClass()
	if !strings.Contains(mergedCSS, "padding:32px;") || !strings.Contains(mergedCSS, "grid-template-columns:repeat(2, 1fr);") {
		t.Errorf("Merge() did not preserve/override Md sub-style:\n%s", mergedCSS)
	}

	if got := Fluid("1rem", "2.5vw", "2rem"); got != "clamp(1rem, 2.5vw, 2rem)" {
		t.Errorf("Fluid() = %q", got)
	}
	ag := AutoGrid("240px", Px(16))
	if !strings.Contains(ag.CSS(), "grid-template-columns:repeat(auto-fit, minmax(240px, 1fr));") {
		t.Errorf("AutoGrid().CSS() = %q", ag.CSS())
	}
	stk := Stack(Px(16))
	if _, sc := stk.CompileClass(); !strings.Contains(sc, "@media (min-width: 768px)") || !strings.Contains(sc, "flex-direction:row;") {
		t.Errorf("Stack().CompileClass() = %q", sc)
	}
	cb := ContainerBox("card")
	if !strings.Contains(cb.CSS(), "container-type:inline-size;") || !strings.Contains(cb.CSS(), "container-name:card;") {
		t.Errorf("ContainerBox().CSS() = %q", cb.CSS())
	}
}

func TestKeyframesAndReducedMotion(t *testing.T) {
	floatKF := DefineKeyframes("dm-float", map[string]Style{
		"100%": {Extra: map[string]string{"transform": "translate(0,0)"}},
		"50%":  {Extra: map[string]string{"transform": "translate(20px,10px)"}},
		"0%":   {Extra: map[string]string{"transform": "translate(0,0)"}},
	})
	kfCSS := floatKF.CSS()
	wantKF := "@keyframes dm-float{0%{transform:translate(0,0);}50%{transform:translate(20px,10px);}100%{transform:translate(0,0);}}\n"
	if kfCSS != wantKF {
		t.Fatalf("Keyframes.CSS() =\n%q\nwant:\n%q", kfCSS, wantKF)
	}

	fadeKF := DefineKeyframes("dm-fade", map[string]Style{
		"to":   {Opacity: "1"},
		"from": {Opacity: "0"},
	})
	if got := fadeKF.CSS(); got != "@keyframes dm-fade{from{opacity:0;}to{opacity:1;}}\n" {
		t.Fatalf("fade Keyframes.CSS() = %q", got)
	}

	animated := Style{
		Padding:       Px(16),
		Extra:         map[string]string{"animation": "dm-float 19s ease-in-out infinite"},
		ReducedMotion: ReducedMotionNone(),
		Keyframes:     []Keyframes{floatKF},
	}
	if !animated.HasRules() {
		t.Fatalf("expected animated Style.HasRules() = true")
	}

	cls, css := animated.CompileClass()
	if cls == "" {
		t.Fatalf("expected non-empty compiled class")
	}
	wantMedia := "@media (prefers-reduced-motion: reduce){." + cls + "{animation:none !important;transition:none !important;}}"
	if !strings.Contains(css, wantMedia) {
		t.Errorf("expected reduced-motion media rule in:\n%s", css)
	}

	keys, rules := animated.CompileAtRules()
	if len(keys) != 1 || keys[0] != "@keyframes dm-float" || rules[0] != wantKF {
		t.Fatalf("unexpected CompileAtRules(): keys=%v rules=%v", keys, rules)
	}

	// Merge preserves/overrides ReducedMotion and Keyframes
	merged := animated.Merge(Style{
		Keyframes: []Keyframes{fadeKF},
	})
	mKeys, _ := merged.CompileAtRules()
	if len(mKeys) != 2 || mKeys[0] != "@keyframes dm-float" || mKeys[1] != "@keyframes dm-fade" {
		t.Fatalf("Merge() lost keyframes: %v", mKeys)
	}
}

func TestStyleCSSSanitization(t *testing.T) {
	malicious := Style{
		Color: "red}body{display:none",
		Bg:    "white;</style><script>alert(1)</script>",
		Extra: map[string]string{
			"color:red;x": "blue",
			"margin":      "0; position: fixed",
			"--ok":        "url(data:image/png;base64,AAA)",
		},
		Hover: &Style{
			Color: "blue\n}*{display:none}",
		},
		Container: map[string]*Style{
			"400px){body{display:none": {Padding: "10px"},
			"500px":                    {Padding: "20px"},
		},
		Keyframes: []Keyframes{
			DefineKeyframes("bad{}name", map[string]Style{
				"from": {Opacity: "0"},
			}),
			DefineKeyframes("good-name", map[string]Style{
				"from{}": {Opacity: "0"},
				"100%":   {Opacity: "1"},
			}),
		},
	}

	inline := malicious.CSS()
	if strings.Contains(inline, "</style") || strings.Contains(inline, "position: fixed") || strings.Contains(inline, "color:red;x") {
		t.Fatalf("malicious inline CSS leaked through: %s", inline)
	}
	if !strings.Contains(inline, "--ok:url(data:image/png;base64,AAA);") {
		t.Fatalf("legitimate data:image CSS property should be preserved, got: %s", inline)
	}

	_, rules := malicious.CompileClass()
	if strings.Contains(rules, "display:none") || strings.Contains(rules, "</style") {
		t.Fatalf("malicious rule escaped into stylesheet: %s", rules)
	}
	if !strings.Contains(rules, "@container (min-width: 500px){") {
		t.Fatalf("legitimate container rule dropped: %s", rules)
	}

	_, kfRules := malicious.CompileAtRules()
	if len(kfRules) != 1 || !strings.Contains(kfRules[0], "@keyframes good-name{100%{opacity:1;}}") {
		t.Fatalf("unexpected compiled keyframes: %v", kfRules)
	}
}

func TestLayoutAndPositionFields(t *testing.T) {
	overlay := Style{
		Display:   "block",
		Position:  "absolute",
		Inset:     "0",
		Top:       "8px",
		Right:     "auto",
		Bottom:    "auto",
		Left:      "50%",
		ZIndex:    "0",
		Overflow:  "hidden",
		BoxSizing: "border-box",
		Width:     Pct(100),
		Transform: "translateX(-50%)",
		Animation: "dm-fade .3s ease both",
	}
	want := "display:block;width:100%;position:absolute;inset:0;top:8px;right:auto;bottom:auto;left:50%;z-index:0;overflow:hidden;box-sizing:border-box;transform:translateX(-50%);animation:dm-fade .3s ease both;"
	if got := overlay.CSS(); got != want {
		t.Fatalf("CSS() =\n%q\nwant:\n%q", got, want)
	}
	if got := overlay.CSS(); got != want {
		t.Fatalf("CSS() is not deterministic: %q", got)
	}

	// Typed fields still sit before Extra, so Extra keeps the last word.
	withExtra := Style{Position: "relative", Extra: map[string]string{"position": "sticky"}}
	if got := withExtra.CSS(); got != "position:relative;position:sticky;" {
		t.Fatalf("CSS() with Extra = %q", got)
	}

	// Unsafe values are dropped like any other typed field.
	unsafe := Style{Position: "fixed;color:red", Transform: "none}body{display:none", ZIndex: "1"}
	if got := unsafe.CSS(); got != "z-index:1;" {
		t.Fatalf("unsafe CSS() = %q", got)
	}

	responsive := Style{
		Position: "relative",
		Overflow: "auto",
		Sm:       &Style{Position: "sticky", Top: "0"},
		Md:       &Style{Inset: "auto 0 0 auto", ZIndex: "10"},
		Hover:    &Style{Transform: "scale(1.02)"},
		Dark:     &Style{Overflow: "visible", Animation: "none"},
	}
	cls, css := responsive.CompileClass()
	if cls == "" {
		t.Fatalf("expected non-empty compiled class")
	}
	for _, want := range []string{
		"." + cls + "{position:relative;overflow:auto;}",
		"." + cls + ":hover{transform:scale(1.02);}",
		"body.dark ." + cls + "{overflow:visible;animation:none;}",
		"@media (min-width: 640px){." + cls + "{position:sticky;top:0;}}",
		"@media (min-width: 768px){." + cls + "{inset:auto 0 0 auto;z-index:10;}}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("compiled CSS missing %q\nGot:\n%s", want, css)
		}
	}

	merged := overlay.Merge(Style{Position: "fixed", ZIndex: "50", Animation: "none"})
	wantMerged := "display:block;width:100%;position:fixed;inset:0;top:8px;right:auto;bottom:auto;left:50%;z-index:50;overflow:hidden;box-sizing:border-box;transform:translateX(-50%);animation:none;"
	if got := merged.CSS(); got != wantMerged {
		t.Fatalf("Merge().CSS() =\n%q\nwant:\n%q", got, wantMerged)
	}
	if kept := overlay.Merge(Style{}); kept.CSS() != want {
		t.Fatalf("Merge(Style{}) lost fields: %q", kept.CSS())
	}

	kf := DefineKeyframes("dm-slide", map[string]Style{
		"from": {Transform: "translateY(12px)", Opacity: "0"},
		"to":   {Transform: "none", Opacity: "1"},
	})
	if got := kf.CSS(); got != "@keyframes dm-slide{from{opacity:0;transform:translateY(12px);}to{opacity:1;transform:none;}}\n" {
		t.Fatalf("Keyframes.CSS() = %q", got)
	}
}
