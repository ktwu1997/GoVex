package styles

import (
	"strings"
	"testing"
)

var benchmarkCompiledClass, benchmarkCompiledCSS string

func BenchmarkStyleCompileClass(b *testing.B) {
	for _, tc := range []struct {
		name  string
		style Style
		rule  string
	}{
		{
			name:  "inline_only",
			style: Style{Bg: Colors.White, Padding: Px(12)},
		},
		{
			name:  "hover",
			style: Style{Padding: Px(12), Hover: &Style{Bg: Colors.Gray100}},
			rule:  ":hover{background:#f3f4f6;}",
		},
		{
			name: "responsive",
			style: Style{
				Padding: Px(12),
				Hover:   &Style{Bg: Colors.Gray100},
				Dark:    &Style{Color: Colors.White},
				Md:      &Style{Padding: Px(24)},
				Container: map[string]*Style{
					"480px": {FlexDirection: "row"},
					"720px": {FlexDirection: "column"},
				},
			},
			rule: "@media (min-width: 768px)",
		},
	} {
		b.Run(tc.name, func(b *testing.B) {
			class, css := tc.style.CompileClass()
			if tc.rule == "" {
				if class != "" || css != "" {
					b.Fatalf("inline-only CompileClass() = (%q, %q), want empty class and CSS", class, css)
				}
			} else if !strings.HasPrefix(class, "gx-") || !strings.Contains(css, "."+class) ||
				!strings.Contains(css, tc.rule) {
				b.Fatalf("CompileClass() = (%q, %q), want a generated class and %q", class, css, tc.rule)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchmarkCompiledClass, benchmarkCompiledCSS = tc.style.CompileClass()
			}
		})
	}
}
