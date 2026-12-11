package router

import (
	"testing"

	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

var benchmarkMatchResult MatchResult

func BenchmarkTreeMatch(b *testing.B) {
	tree := NewTree()
	page := func(*goxrt.Context, *Nav, Params) (goxrt.Component, bool) { return nil, false }
	for _, pattern := range []string{"/", "/projects/new", "/projects/{id}/edit", "/docs/{path...}"} {
		if err := tree.Add(pattern, page); err != nil {
			b.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, path, pattern string
		param, value        string
	}{
		{name: "static", path: "/projects/new", pattern: "/projects/new"},
		{name: "parameter", path: "/projects/42/edit", pattern: "/projects/{id}/edit", param: "id", value: "42"},
		{name: "catch_all", path: "/docs/routing/radix-tree", pattern: "/docs/{path...}", param: "path", value: "routing/radix-tree"},
		{name: "miss", path: "/projects/42/unknown"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			got := tree.Match(tc.path)
			if got.Matched != (tc.pattern != "") || got.Pattern != tc.pattern ||
				(tc.param != "" && got.Params[tc.param] != tc.value) {
				b.Fatalf("Match(%q): matched=%t pattern=%q params=%v", tc.path, got.Matched, got.Pattern, got.Params)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchmarkMatchResult = tree.Match(tc.path)
			}
		})
	}
}
