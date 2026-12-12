package vex

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/newoxanamerym/GoVex/internal/diag"
	"github.com/newoxanamerym/GoVex/internal/modfile"
	goxparser "github.com/newoxanamerym/GoVex/internal/parser"
)

const taskBoardFixture = `mod tasks

from "ui" use { Card, Button, Badge }
from "services" use db

import (
    "strings"
)

export component TaskBoard(projectID int) {
    tasks, err := db.GetTasks(projectID)
    if err != nil {
        return <p class="error">Impossible de charger les tâches</p>
    }

    state items = tasks
    state input = ""

    onCreate := func() {
        title := strings.TrimSpace(input)
        if title == "" {
            @js(window.alert("Le titre ne peut pas être vide"))
            return
        }

        created, err := db.CreateTask(projectID, title)
        if err != nil {
            @js(console.error("Erreur:", $err.Error()))
            return
        }

        items = append(items, created)
        input = ""
    }

    onRename := func(id int, current string) {
        newTitle := @js[string](window.prompt("Nouveau titre :", $current))
        if newTitle != "" {
            db.RenameTask(id, newTitle)
            @js(navigator.clipboard.writeText($newTitle))
        }
    }

    return (
        <Card title="Tâches du projet">
            <form onSubmit={onCreate}>
                <input bind={input} placeholder="Nouvelle tâche..." />
                <Button type="submit">Ajouter</Button>
            </form>

            <ul>
                @go(
                    for _, item := range items {
                        <li class={item.Done ? "done" : ""}>
                            <span>{item.Title}</span>
                            <Badge label={item.Status} />
                            <button onClick={() => onRename(item.ID, item.Title)}>
                                Renommer
                            </button>
                        </li>
                    }
                )
            </ul>

            <button onClick={@js(window.scrollTo(0, 0))}>
                Haut de page
            </button>
        </Card>
    )
}
`

func TestCompileTaskBoard(t *testing.T) {
	out, err := CompileSource(taskBoardFixture, DefaultOptions())
	if err != nil {
		t.Fatalf("Vex CompileSource failed: %v", err)
	}

	code := string(out)

	// Verify the generated Go file is 100% syntactically valid Go
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "taskboard_gox.go", code, parser.AllErrors); err != nil {
		t.Fatalf("generated Go is not valid syntax: %v\n%s", err, code)
	}

	// Verify key Vex transformations
	checks := []string{
		"package tasks",
		"type TaskBoardComponent struct",
		"func NewTaskBoard(ctx *goxrt.Context, projectID int) *TaskBoardComponent",
		"items := tasks",
		`input := ""`,
		`ctx.RegisterBinder("input"`,
		`ctx.ExecJS("window.alert(\"Le titre ne peut pas être vide\")", nil)`,
		`ctx.ExecJS("console.error(\"Erreur:\", $err.Error())", map[string]any{"err.Error()": err.Error()})`,
		`goxrt.EvalJS[string](ctx, "window.prompt(\"Nouveau titre :\", $current)", map[string]any{"current": current})`,
		`goxrt.Ternary(item.Done, "done", "")`,
		`data-gox-on-submit`,
		`data-gox-on-click`,
		`data-gox-js-click`,
		`data-gox-bind`,
		`goxrt.WriteEscaped(w, item.Title)`,
	}

	for _, want := range checks {
		if !strings.Contains(code, want) {
			t.Errorf("generated Go missing expected snippet %q\n--- generated ---\n%s", want, code)
		}
	}
}

func TestCompileFileWritesToOutDir(t *testing.T) {
	src := `mod demo

export component Counter(start int) {
    state count = start

    inc := func() {
        count++
    }

    return (
        <div class="counter">
            <span>{count}</span>
            <button onClick={inc}>+1</button>
        </div>
    )
}
`
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "Counter.gox")
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmp, ".gox", "gen")
	genPath, err := CompileFile(srcPath, outDir, DefaultOptions())
	if err != nil {
		t.Fatalf("CompileFile failed: %v", err)
	}

	wantPath := filepath.Join(outDir, "demo", "counter_gox.go")
	if genPath != wantPath {
		t.Fatalf("genPath = %q, want %q", genPath, wantPath)
	}

	genBytes, err := os.ReadFile(genPath)
	if err != nil {
		t.Fatalf("read generated file: %v", err)
	}

	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, genPath, genBytes, parser.AllErrors); err != nil {
		t.Fatalf("generated file has syntax error: %v\n%s", err, string(genBytes))
	}
}

func TestFromUseDefaultModuleAndErrors(t *testing.T) {
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "core", "components")
	_ = os.MkdirAll(uiDir, 0o755)
	_ = os.WriteFile(filepath.Join(uiDir, "Header.gox"), []byte(`mod ui
export component Header(title string) {
    return <h1>{title}</h1>
}
`), 0o644)

	mf, err := modfile.Parse(`map { ui -> "./core/components/" }`)
	if err != nil {
		t.Fatal(err)
	}
	mf.RootDir = dir

	opts := DefaultOptions()
	opts.ModFile = mf
	opts.GenModule = "__gox_internal__"

	// 1. Valid default module import: `from "ui" use ui` -> `<ui.Header title="Hi" />`
	validSrc := `mod app
from "ui" use ui
export component App() {
    return (
        <div><ui.Header title="Hi" /></div>
    )
}
`
	out, err := CompileSource(validSrc, opts)
	if err != nil {
		t.Fatalf("expected valid default module compile, got: %v", err)
	}
	code := string(out)
	if !strings.Contains(code, `ui "__gox_internal__/gen/ui"`) || !strings.Contains(code, `ctx.MountChild(`) || !strings.Contains(code, `ui.NewHeader(ctx, "Hi")`) {
		t.Fatalf("unexpected generated Go:\n%s", code)
	}

	// 2. Missing `mod unknown` in "ui" -> error
	missingModSrc := `mod app
from "ui" use unknown
export component App() {
    return <div></div>
}
`
	if _, err := CompileSource(missingModSrc, opts); err == nil {
		t.Errorf("expected error for missing GoX module `mod unknown`")
	}

	// 3. Unexported component `<ui.Secret />` -> E031 error
	unexportedSrc := `mod app
from "ui" use ui
export component App() {
    return <div><ui.Secret /></div>
}
`
	if _, err := CompileSource(unexportedSrc, opts); err == nil || !strings.Contains(err.Error(), "E031") {
		t.Errorf("expected E031 for unexported component `<ui.Secret />`, got: %v", err)
	}
}

func TestVexValidationRules(t *testing.T) {
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "core", "components")
	_ = os.MkdirAll(uiDir, 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "core", "styles"), 0o755)

	// Unexported component in uiDir
	_ = os.WriteFile(filepath.Join(uiDir, "Header.gox"), []byte(`mod ui
component Header(title string) {
    return <h1>{title}</h1>
}
`), 0o644)

	mf, err := modfile.Parse(`map {
    root -> "./core/App.gox"
    ui   -> "./core/components/"
    css  -> "./core/styles/"
}`)
	if err != nil {
		t.Fatal(err)
	}
	mf.RootDir = dir

	baseOpts := DefaultOptions()
	baseOpts.ModFile = mf
	baseOpts.GenModule = "__gox_internal__"

	t.Run("E001 unknown alias with did-you-mean", func(t *testing.T) {
		src := `mod app
from "uii" use { Header }
export component App() { return <div /> }
`
		_, err := CompileSource(src, baseOpts)
		if err == nil || !strings.Contains(err.Error(), "E001") || !strings.Contains(err.Error(), `did you mean "ui"?`) {
			t.Fatalf("expected E001 with suggestion 'ui', got: %v", err)
		}
	})

	t.Run("E002 mod alias used in Go import", func(t *testing.T) {
		src := `mod app
import ("ui")
export component App() { return <div /> }
`
		_, err := CompileSource(src, baseOpts)
		if err == nil || !strings.Contains(err.Error(), "E002") {
			t.Fatalf("expected E002, got: %v", err)
		}
	})

	t.Run("E030 module name mismatch with directory alias", func(t *testing.T) {
		src := `mod widgets
export component Badge() { return <span /> }
`
		opts := baseOpts
		opts.SourceFile = filepath.Join(uiDir, "Badge.gox")
		_, err := CompileSource(src, opts)
		if err == nil || !strings.Contains(err.Error(), "E030") {
			t.Fatalf("expected E030, got: %v", err)
		}
	})

	t.Run("E031 unexported named component with hint", func(t *testing.T) {
		src := `mod app
from "ui" use { Header }
export component App() { return <Header title="Hi" /> }
`
		_, err := CompileSource(src, baseOpts)
		if err == nil || !strings.Contains(err.Error(), "E031") || !strings.Contains(err.Error(), `add "export"`) {
			t.Fatalf("expected E031 with export hint, got: %v", err)
		}
	})

	t.Run("E032 import cycle", func(t *testing.T) {
		// Create cycle: root -> ui -> root
		_ = os.WriteFile(filepath.Join(dir, "core", "App.gox"), []byte(`mod app
from "ui" use { Header }
export component App() { return <div /> }
`), 0o644)
		_ = os.WriteFile(filepath.Join(uiDir, "Header.gox"), []byte(`mod ui
from "root" use { App }
export component Header() { return <h1 /> }
`), 0o644)

		src := `mod app
from "ui" use { Header }
export component App() { return <div /> }
`
		_, err := CompileSource(src, baseOpts)
		if err == nil || !strings.Contains(err.Error(), "E032") {
			t.Fatalf("expected E032 import cycle, got: %v", err)
		}
	})
}

func TestCompileResponsiveStyle(t *testing.T) {
	src := `mod demo

import (
	"gox/styles"
)

export component App() {
	cardStyle := styles.Style{
		Padding: styles.Px(16),
		Md:      &styles.Style{Padding: styles.Px(32)},
	}
	plainStyle := styles.Style{Color: styles.Colors.Blue600}

	return (
		<div class="hero" style={cardStyle}>
			<span style={plainStyle}>Responsive</span>
		</div>
	)
}
`
	res, err := CompileSource(src, DefaultOptions())
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(res)
	if _, err := parser.ParseFile(token.NewFileSet(), "app.go", code, parser.AllErrors); err != nil {
		t.Fatalf("generated Go invalid: %v\n%s", err, code)
	}
	if !strings.Contains(code, `goxrt.WriteClassAndStyle(w, ctx, "hero", cardStyle)`) {
		t.Errorf("expected WriteClassAndStyle with merged class 'hero', got:\n%s", code)
	}
	if !strings.Contains(code, `goxrt.WriteClassAndStyle(w, ctx, "", plainStyle)`) {
		t.Errorf("expected WriteClassAndStyle for dynamic plainStyle without class, got:\n%s", code)
	}
}

func TestStrictGoImportRejectsCSSAndRelative(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "css inside import block",
			src: `mod app
import (
	"fmt"
	"./styles/app.css"
)
export component App() { return <div>{fmt.Sprint(1)}</div> }
`,
			want: "cannot be imported via Go import",
		},
		{
			name: "css single import",
			src: `mod app
import "./app.css"
export component App() { return <div /> }
`,
			want: "cannot be imported via Go import",
		},
		{
			name: "relative go package import",
			src: `mod app
import (
	"./services"
)
export component App() { return <div /> }
`,
			want: "relative import",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+" without ModFile", func(t *testing.T) {
			_, err := CompileSource(tc.src, DefaultOptions())
			if err == nil || !strings.Contains(err.Error(), "E003") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected E003 containing %q, got: %v", tc.want, err)
			}
		})
		t.Run(tc.name+" with ModFile", func(t *testing.T) {
			opts := DefaultOptions()
			mf, parseErr := modfile.Parse(`map { css -> "./core/styles/" }`)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			mf.RootDir = t.TempDir()
			opts.ModFile = mf
			_, err := CompileSource(tc.src, opts)
			if err == nil || !strings.Contains(err.Error(), "E003") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected E003 containing %q, got: %v", tc.want, err)
			}
		})
	}
}

func TestFromUseCSSImports(t *testing.T) {
	dir := t.TempDir()
	stylesDir := filepath.Join(dir, "core", "styles")
	if err := os.MkdirAll(stylesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(stylesDir, "app.css"), []byte("body { margin: 0; }"), 0o644)
	_ = os.WriteFile(filepath.Join(stylesDir, "theme.css"), []byte(".dark { color: #fff; }"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map {
	css -> "./core/styles/"
}`), 0o644)

	mf, err := modfile.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	opts := DefaultOptions()
	opts.ModFile = mf
	opts.GenModule = "__gox_internal__"

	t.Run("single CSS import", func(t *testing.T) {
		src := `mod app
from "css" use "app.css"
export component App() { return <div /> }
`
		res, err := CompileSource(src, opts)
		if err != nil {
			t.Fatalf("CompileSource failed: %v", err)
		}
		if !strings.Contains(string(res), "body { margin: 0; }") {
			t.Errorf("expected app.css embedded in Styles(), got:\n%s", string(res))
		}
	})

	t.Run("multi CSS import", func(t *testing.T) {
		src := `mod app
from "css" use { "app.css", "theme.css" }
export component App() { return <div /> }
`
		res, err := CompileSource(src, opts)
		if err != nil {
			t.Fatalf("CompileSource failed: %v", err)
		}
		code := string(res)
		if !strings.Contains(code, "body { margin: 0; }") || !strings.Contains(code, ".dark { color: #fff; }") {
			t.Errorf("expected both CSS files embedded in Styles(), got:\n%s", code)
		}
	})

	t.Run("missing CSS triggers E004 did-you-mean", func(t *testing.T) {
		src := `mod app
from "css" use "ap.css"
export component App() { return <div /> }
`
		_, err := CompileSource(src, opts)
		if err == nil || !strings.Contains(err.Error(), "E004") || !strings.Contains(err.Error(), `did you mean "app.css"?`) {
			t.Fatalf("expected E004 with did-you-mean 'app.css', got: %v", err)
		}
	})
}

func TestSameModuleSiblingComponentResolution(t *testing.T) {
	dir := t.TempDir()
	uiDir := filepath.Join(dir, "core", "components")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(uiDir, "Hero.gox"), []byte(`mod ui
export component Hero() { return <h1>Hero</h1> }
`), 0o644)
	mainPath := filepath.Join(uiDir, "Main.gox")
	_ = os.WriteFile(mainPath, []byte(`mod ui
export component Main() { return <div><Hero /></div> }
`), 0o644)

	outDir := filepath.Join(dir, "gen")
	outPath, err := CompileFile(mainPath, outDir, DefaultOptions())
	if err != nil {
		t.Fatalf("CompileFile failed: %v", err)
	}
	codeBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	code := string(codeBytes)
	if !strings.Contains(code, "NewHero(ctx)") {
		t.Errorf("expected same-module sibling component call NewHero(ctx), got:\n%s", code)
	}
	if strings.Contains(code, `data-gox-component="Hero"`) {
		t.Errorf("unexpected fallback data-gox-component=\"Hero\" in generated code:\n%s", code)
	}
}

func TestTopLevelGoDeclsCompile(t *testing.T) {
	src := `mod app

import (
	"fmt"
	"govex/styles"
)

const DefaultTitle = "Ready"

type Item struct {
	ID    int
	Title string
}

func (i Item) Status() string {
	return fmt.Sprintf("%s: %s", DefaultTitle, i.Title)
}

var cardStyle = styles.Style{
	Padding: styles.Px(16),
	Md:      &styles.Style{Padding: styles.Px(24)},
}

export component App() {
	it := Item{ID: 1, Title: "GoVex"}
	return <div style={cardStyle}>{it.Status()}</div>
}
`
	res, err := CompileSource(src, DefaultOptions())
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(res)
	if _, err := parser.ParseFile(token.NewFileSet(), "app.go", code, parser.AllErrors); err != nil {
		t.Fatalf("generated Go invalid: %v\n%s", err, code)
	}
	for _, want := range []string{
		`const DefaultTitle = "Ready"`,
		`type Item struct`,
		`func (i Item) Status() string`,
		`var cardStyle = styles.Style`,
	} {
		if !strings.Contains(code, want) {
			t.Errorf("generated Go missing %q:\n%s", want, code)
		}
	}
}

func TestTopLevelGoDeclSyntaxErrorLineMapping(t *testing.T) {
	src := `mod app

import "strings"

type Item struct {
	ID int
	Title string
	Done bool
	Status() string
}

export component App() {
	_ = strings.TrimSpace("x")
	return <div />
}
`
	_, err := CompileSource(src, DefaultOptions())
	if err == nil || !strings.Contains(err.Error(), "E005") {
		t.Fatalf("expected E005 error for method inside struct, got: %v", err)
	}
	// `Status() string` is on line 9 of the .gox source
	if !strings.Contains(err.Error(), ":9:") {
		t.Errorf("expected error mapped to line 9, got:\n%v", err)
	}
}

func TestCompileDerivedState(t *testing.T) {
	src := `mod app

export component App() {
	type Project struct {
		Name string
	}

	projects := []Project{
		{Name: "Field Notes"},
		{Name: "Northbank"},
	}

	formatName := func(p Project) string {
		return "[" + p.Name + "]"
	}

	state selected = 0
	derived selectedProject = projects[selected]
	derived label string = formatName(selectedProject)

	selectNext := func() {
		selected = (selected + 1) % len(projects)
		_ = label
	}

	return (
		<div>
			<h1>{selectedProject.Name}</h1>
			<span>{label}</span>
			<button type="button" onClick={selectNext}>Next</button>
		</div>
	)
}
`
	res, err := CompileSource(src, DefaultOptions())
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(res)
	if _, err := parser.ParseFile(token.NewFileSet(), "app.go", code, parser.AllErrors); err != nil {
		t.Fatalf("generated Go invalid: %v\n%s", err, code)
	}
	for _, want := range []string{
		"selectedProject := projects[selected]",
		"var label string = formatName(selectedProject)",
		"selectedProject = projects[selected]",
		"label = formatName(selectedProject)",
	} {
		if !strings.Contains(code, want) {
			t.Errorf("generated Go missing %q:\n%s", want, code)
		}
	}
}

func TestLintStaleDerivedWarningW033(t *testing.T) {
	staleSrc := `mod app

export component App() {
	state selected = 0
	projects := []string{"A", "B"}
	label := "selected"
	selectedProject := projects[selected]
	var selectedCopy = selectedProject
	onNext := func() {
		selected = 1
	}
	return (
		<div>
			<span>{label}</span>
			<span>{selectedCopy}</span>
			<button type="button" onClick={onNext}>Next</button>
		</div>
	)
}
`
	astFile, err := goxparser.Parse(staleSrc)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	opts := DefaultOptions()
	opts.SourceFile = "App.gox"
	warnings := Lint(astFile, opts)
	if len(warnings) != 1 {
		t.Fatalf("expected 1 W033 warning, got %d: %+v", len(warnings), warnings)
	}
	if warnings[0].Code != "W033" || warnings[0].Line != 7 {
		t.Errorf("unexpected warning: %+v (want W033 on line 7)", warnings[0])
	}
	if len(warnings[0].Hints) == 0 || !strings.Contains(warnings[0].Hints[0], "derived selectedProject = projects[selected]") {
		t.Errorf("expected derived hint, got: %+v", warnings[0].Hints)
	}

	// Test var declaration also triggers W033
	varSrc := `mod app

export component App() {
	state selected = 0
	projects := []string{"A", "B"}
	var selectedProject string = projects[selected]
	return <div>{selectedProject}</div>
}
`
	varAST, err := goxparser.Parse(varSrc)
	if err != nil {
		t.Fatalf("Parse varSrc failed: %v", err)
	}
	varWarnings := Lint(varAST, opts)
	if len(varWarnings) != 1 || varWarnings[0].Code != "W033" || varWarnings[0].Line != 6 {
		t.Fatalf("expected 1 W033 warning on line 6 for var decl, got: %+v", varWarnings)
	}

	// Test derived produces 0 warnings
	cleanSrc := `mod app

export component App() {
	state selected = 0
	projects := []string{"A", "B"}
	derived selectedProject = projects[selected]
	return <div>{selectedProject}</div>
}
`
	cleanAST, err := goxparser.Parse(cleanSrc)
	if err != nil {
		t.Fatalf("Parse cleanSrc failed: %v", err)
	}
	if cleanWarnings := Lint(cleanAST, opts); len(cleanWarnings) != 0 {
		t.Fatalf("expected 0 warnings for derived, got: %+v", cleanWarnings)
	}
}

func TestCompileAppManifestSubRouterAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "core", "pages"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "core", "layouts"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "core", "admin"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "public"), 0o755)

	_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map {
	root    -> "./_app.gox"
	layouts -> "./core/layouts/"
	pages   -> "./core/pages/"
	admin   -> "./core/admin/"
}`), 0o644)

	_ = os.WriteFile(filepath.Join(dir, "core", "layouts", "Main.gox"), []byte(`mod layouts
import "govex/router"
export component Main() {
	return (
		<div>
			<router.Link to="/about" activeClass="cur">About</router.Link>
			<router.Outlet />
		</div>
	)
}`), 0o644)

	_ = os.WriteFile(filepath.Join(dir, "core", "pages", "Pages.gox"), []byte(`mod pages
import "govex/router"
export component Home() { return <h1>Home</h1> }
export component User(nav *router.Nav, id int) {
	nav.SetTitle("User")
	return <h1>User {id}</h1>
}
export component NotFound() { return <h1>404</h1> }
`), 0o644)

	_ = os.WriteFile(filepath.Join(dir, "core", "admin", "router.gox"), []byte(`mod __route__
from "pages" use { Home }
export routes AdminRoutes {
	"/" -> Home
}`), 0o644)

	appPath := filepath.Join(dir, "_app.gox")
	_ = os.WriteFile(appPath, []byte(`mod __app__
from "layouts" use { Main }
from "pages"   use { Home, User, NotFound }
from "admin"   use { AdminRoutes }

app {
	lang          = "en"
	title         = "Studio"
	titleTemplate = "%s | Studio"
	src           = "./core"
	static        = "./public"
	head (
		<link rel="icon" href="/favicon.svg" />
	)
}

routes {
	layout Main
	"/"           -> Home
	"/users/{id}" -> User
	"/admin"      -> AdminRoutes
	"/home"       => "/"
	_             -> NotFound
}
`), 0o644)

	mf, err := modfile.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, ".gox", "gen")
	baseOpts := DefaultOptions()
	baseOpts.ModFile = mf
	baseOpts.GenModule = "__gox_internal__"
	baseOpts.ProjectDir = dir

	// 1. Layout compiles with single router import and router.NewLink / router.NewOutlet
	layoutOut, err := CompileFile(filepath.Join(dir, "core", "layouts", "Main.gox"), outDir, baseOpts)
	if err != nil {
		t.Fatalf("compile Main.gox failed: %v", err)
	}
	layoutCodeBytes, _ := os.ReadFile(layoutOut)
	layoutCode := string(layoutCodeBytes)
	if !strings.Contains(layoutCode, "router.NewLink(") || !strings.Contains(layoutCode, "router.NewOutlet(ctx)") {
		t.Fatalf("expected router.NewLink and router.NewOutlet in layout code:\n%s", layoutCode)
	}

	// 2. Modular sub-router `mod __route__` gets package name `admin` from _mod.gox alias
	subOut, err := CompileFile(filepath.Join(dir, "core", "admin", "router.gox"), outDir, baseOpts)
	if err != nil {
		t.Fatalf("compile admin/router.gox failed: %v", err)
	}
	subCodeBytes, _ := os.ReadFile(subOut)
	subCode := string(subCodeBytes)
	if !strings.HasPrefix(subCode, "// Code generated") || !strings.Contains(subCode, "package admin") || !strings.Contains(subCode, "func AdminRoutes()") {
		t.Fatalf("expected package admin + func AdminRoutes() in sub-router:\n%s", subCode)
	}

	// 3. Root _app.gox compiles AppConfig + BuildRouter with int param strconv conversion and Mount
	appOut, err := CompileFile(appPath, outDir, baseOpts)
	if err != nil {
		t.Fatalf("compile _app.gox failed: %v", err)
	}
	appCodeBytes, _ := os.ReadFile(appOut)
	appCode := string(appCodeBytes)
	for _, want := range []string{
		`func AppConfig() AppDocConfig`,
		`Transitions:   "none",`,
		`HeadHTML:      "<link rel=\"icon\" href=\"/favicon.svg\" />"`,
		`func BuildRouter() *goxrouter.Tree`,
		`strconv.Atoi(params["id"])`,
		`pages.NewUser(ctx, nav, __p_id)`,
		`tree.Mount("/admin", admin.AdminRoutes()`,
		`tree.Redirect("/home", "/")`,
	} {
		if !strings.Contains(appCode, want) {
			t.Fatalf("missing %q in compiled _app.gox:\n%s", want, appCode)
		}
	}

	// 4. E040: component requires param missing from route pattern
	badParamApp := `mod __app__
from "pages" use { User }
routes {
	"/profile" -> User
}`
	opts := baseOpts
	opts.SourceFile = appPath
	opts.SourceDir = dir
	if _, err := CompileSource(badParamApp, opts); err == nil || !strings.Contains(err.Error(), "E040") {
		t.Fatalf("expected E040 for missing route param, got: %v", err)
	}

	// 5. E042: conflicting routes in same block
	conflictApp := `mod __app__
from "pages" use { Home }
routes {
	"/items/{id}"   -> Home
	"/items/{slug}" -> Home
}`
	if _, err := CompileSource(conflictApp, opts); err == nil || !strings.Contains(err.Error(), "E042") {
		t.Fatalf("expected E042 for conflicting route params, got: %v", err)
	}

	// 6. E043: nonexistent app.src and app.static directories
	badPathsApp := `mod __app__
from "pages" use { Home }
app {
	lang   = "en"
	src    = "./NoExistcore"
	static = "./noPublic"
}
routes {
	"/" -> Home
}`
	_, err = CompileSource(badPathsApp, opts)
	if err == nil || !strings.Contains(err.Error(), "E043") ||
		!strings.Contains(err.Error(), `app.src directory "./NoExistcore"`) ||
		!strings.Contains(err.Error(), `app.static directory "./noPublic"`) {
		t.Fatalf("expected E043 diagnostics for missing src and static dirs, got: %v", err)
	}

	// 7. E043: invalid app.transitions mode and valid explicit slide mode
	badTransApp := `mod __app__
from "pages" use { Home }
app {
	lang        = "en"
	transitions = "zoom"
}
routes {
	"/" -> Home
}`
	if _, err = CompileSource(badTransApp, baseOpts); err == nil || !strings.Contains(err.Error(), "E043") || !strings.Contains(err.Error(), `invalid app.transitions mode "zoom"`) {
		t.Fatalf("expected E043 diagnostic for invalid transitions mode, got: %v", err)
	}

	slideApp := `mod __app__
from "pages" use { Home }
app {
	lang        = "en"
	transitions = "slide"
}
routes {
	"/" -> Home
}`
	slideCode, err := CompileSource(slideApp, opts)
	if err != nil {
		t.Fatalf("expected slide transitions config to compile, got: %v", err)
	}
	if !strings.Contains(string(slideCode), `Transitions:   "slide",`) {
		t.Fatalf("expected Transitions: \"slide\" in compiled code:\n%s", string(slideCode))
	}
}

func TestLintAccessibilityWarnings(t *testing.T) {
	opts := DefaultOptions()
	opts.SourceFile = "App.gox"

	assertWarnings := func(t *testing.T, src string, want []struct {
		code string
		line int
	}) {
		t.Helper()
		astFile, err := goxparser.Parse(src)
		if err != nil {
			t.Fatalf("Parse failed: %v\n%s", err, src)
		}
		warnings := Lint(astFile, opts)
		if len(warnings) != len(want) {
			t.Fatalf("expected %d warnings, got %d: %+v", len(want), len(warnings), warnings)
		}
		for i, w := range warnings {
			if w.Severity != diag.Warning {
				t.Errorf("warning[%d] severity = %v, want Warning", i, w.Severity)
			}
			if w.Code != want[i].code || w.Line != want[i].line {
				t.Errorf("warning[%d] = (%s, line %d, msg=%q), want (%s, line %d)",
					i, w.Code, w.Line, w.Message, want[i].code, want[i].line)
			}
		}
	}

	t.Run("W034_img_missing_alt_normal_goblock_and_early_return", func(t *testing.T) {
		src := `mod app

export component App(show bool) {
	if show {
		return <img src="/early.png" />
	}
	items := []string{"/one.png"}
	return (
		<div>
			<img src="/hero.png" />
			@go(for _, src := range items { <img src={src} /> })
		</div>
	)
}
`
		assertWarnings(t, src, []struct {
			code string
			line int
		}{
			{"W034", 10},
			{"W034", 11},
			{"W034", 5},
		})
	})

	t.Run("W035_button_missing_or_invalid_type", func(t *testing.T) {
		src := `mod app

export component App() {
	return (
		<div>
			<button onClick={() => {}}>Missing</button>
			<button type="invalid">Bad</button>
		</div>
	)
}
`
		assertWarnings(t, src, []struct {
			code string
			line int
		}{
			{"W035", 6},
			{"W035", 7},
		})
	})

	t.Run("W036_links_and_router_link_checks", func(t *testing.T) {
		src := `mod app

import "govex/router"

export component App() {
	return (
		<div>
			<a onClick={() => {}}>JS action</a>
			<a href="#" onClick={() => {}}>Hash click</a>
			<a>Missing href</a>
			<a to="/about">Wrong attr</a>
			<router.Link>No to</router.Link>
			<router.Link href="/about">Href on router.Link</router.Link>
			<router.Link to="/about" onClick={() => {}}>Both to and onClick</router.Link>
		</div>
	)
}
`
		assertWarnings(t, src, []struct {
			code string
			line int
		}{
			{"W036", 8},
			{"W036", 9},
			{"W036", 10},
			{"W036", 11},
			{"W036", 12},
			{"W036", 13},
			{"W036", 14},
		})
	})

	t.Run("W036_aliased_router_link", func(t *testing.T) {
		src := `mod app

import r "govex/router"

export component App() {
	return <r.Link href="/x">Aliased</r.Link>
}
`
		assertWarnings(t, src, []struct {
			code string
			line int
		}{
			{"W036", 6},
		})
	})

	t.Run("W037_unlabelled_form_fields_normal_goblock_and_early_return", func(t *testing.T) {
		src := `mod app

export component App(show bool, fields []string) {
	if show {
		return <textarea rows="3"></textarea>
	}
	return (
		<form>
			<input placeholder="Name" />
			<input type="email" aria-label="" />
			<select><option value="a">A</option></select>
			<label>Name</label>
			<input type="TEXT" title="   " />
			@go(for _, f := range fields { <input name={f} /> })
			<span><input id="orphan" /></span>
			<label for="   ">Blank</label>
			<input id={fields[0]} />
		</form>
	)
}
`
		assertWarnings(t, src, []struct {
			code string
			line int
		}{
			{"W037", 9},
			{"W037", 10},
			{"W037", 11},
			{"W037", 13},
			{"W037", 14},
			{"W037", 15},
			{"W037", 17},
			{"W037", 5},
		})
	})

	t.Run("W038_clickable_div_span_without_role_or_tabindex", func(t *testing.T) {
		src := `mod app

export component App(items []string) {
	if len(items) == 0 {
		return <div onClick={() => {}}>Empty</div>
	}
	return (
		<section>
			<div onClick={() => {}}>Plain</div>
			<span role="button" onClick={() => {}}>Role only</span>
			<div tabindex="0" onClick={@js(console.log(1))}>Tabindex only</div>
			<span role="presentation" tabindex="0" onClick={() => {}}>Presentation</span>
			@go(for _, it := range items { <span onClick={() => {}}>{it}</span> })
			<div role="button" tabindex="abc" onClick={() => {}}>Bad tabindex</div>
		</section>
	)
}
`
		assertWarnings(t, src, []struct {
			code string
			line int
		}{
			{"W038", 9},
			{"W038", 10},
			{"W038", 11},
			{"W038", 12},
			{"W038", 13},
			{"W038", 14},
			{"W038", 5},
		})
	})

	t.Run("zero_false_positives_on_valid_accessible_markup", func(t *testing.T) {
		src := `mod app

import "govex/router"

export component Button() {
	return <span>Custom component</span>
}

export component App(desc string, kind string, url string, id string) {
	return (
		<div>
			<img src="/a.png" alt="Logo" />
			<img src="/deco.png" alt="" />
			<img src="/dyn.png" alt={desc} />
			<button type="button" onClick={() => {}}>Click</button>
			<button type="submit">Submit</button>
			<button type="reset">Reset</button>
			<button type={kind}>Dynamic</button>
			<a href="/about">About</a>
			<a href="#section">Section</a>
			<a href={url}>Dynamic</a>
			<a href="https://go.dev" onClick={() => {}}>Tracked outbound</a>
			<a id="top"></a>
			<router.Link to="/about">About</router.Link>
			<router.Link to={"/u/" + id}>User</router.Link>
			<Button>Hi</Button>
			<label>Name <input bind={desc} /></label>
			<label><span>Email</span><span><input type="email" /></span></label>
			<label>@go(for _, k := range []string{kind} { <input name={k} /> })</label>
			<label><select><option>A</option></select></label>
			<input aria-label="Search" />
			<input aria-labelledby="search-heading" />
			<textarea title="Notes"></textarea>
			<select aria-label={desc}><option>A</option></select>
			<input type="hidden" name="csrf" value="x" />
			<input type="HIDDEN" name="token" />
			<input type="submit" value="Send" />
			<input type="reset" />
			<input type="button" value="Go" />
			<input type="image" src="/go.png" alt="Go" />
			<input type={kind} />
			<label for="email">Email</label>
			<input id="email" type="email" />
			<label for={id}>Dynamic</label>
			<input id={id} />
			<div role="button" tabindex="0" onClick={() => {}}>Div button</div>
			<span role="link" tabIndex="-1" onClick={@js(console.log(1))}>Span link</span>
			<div>No handler</div>
			<span class="badge">Static</span>
		</div>
	)
}
`
		assertWarnings(t, src, nil)
	})
}

func TestLiveBindAndInputChangeCodegen(t *testing.T) {
	opts := DefaultOptions()
	opts.SourceFile = "App.gox"

	src := `mod app

export component App() {
	state search = ""
	state custom = ""
	state query = ""
	state onlyOpen = false

	onCategory := func() {
		query = "cat"
	}

	return (
		<div>
			<input bind:live={search} />
			<input bind:live:300={custom} />
			<input type="checkbox" bind:live={onlyOpen} />
			<input onInput={(v) => query = v} onChange={onCategory} />
			<input onInput={@js(console.log(1))} />
		</div>
	)
}
`
	outBytes, err := CompileSource(src, opts)
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(outBytes)

	if _, parseErr := parser.ParseFile(token.NewFileSet(), "", code, 0); parseErr != nil {
		t.Fatalf("compiled Go output failed go/parser.ParseFile: %v\n%s", parseErr, code)
	}

	for _, want := range []string{
		`goxrt.WriteAttr(w, "data-gox-bind", "search")`,
		`goxrt.WriteAttr(w, "data-gox-live", "150")`,
		`goxrt.WriteAttr(w, "data-gox-bind", "custom")`,
		`goxrt.WriteAttr(w, "data-gox-live", "300")`,
		`func(v string) { onlyOpen = (v == "true") }`,
		`if onlyOpen {`,
		`" checked"`,
		`if __v, ok := __args[0].(string); ok {`,
		`v = __v`,
		`query = v`,
		`onCategory()`,
		`"data-gox-on-input"`,
		`"data-gox-on-change"`,
		`"data-gox-js-input"`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("expected %q in compiled code:\n%s", want, code)
		}
	}

	badSrc := `mod app

export component App() {
	state search = ""
	return <input bind:live:abc={search} />
}
`
	if _, err := CompileSource(badSrc, opts); err == nil || !strings.Contains(err.Error(), "debounce") {
		t.Fatalf("expected invalid debounce compile error, got: %v", err)
	}
}

func TestNumericBindCodegen(t *testing.T) {
	opts := DefaultOptions()
	opts.SourceFile = "App.gox"

	src := `mod app

import (
	"math"
	"strconv"
)

export component App() {
	state qty = 1
	state offset = -2
	state count int = 0
	state total int64 = 0
	state big = int64(7)
	state volume = 0.5
	state price float64 = 0
	state ratio = 1e3
	state name = ""
	state agree = false
	label := strconv.Itoa(qty)
	rounded := math.Round(volume)

	return (
		<div>
			<input type="number" bind:live={qty} />
			<input type="number" bind={offset} />
			<input type="number" bind={count} />
			<input type="number" bind={total} />
			<input type="number" bind={big} />
			<input type="range" bind:live={volume} />
			<input type="number" bind={price} />
			<input type="number" bind={ratio} />
			<input bind={name} />
			<input type="checkbox" bind={agree} />
			<p>{label} {rounded}</p>
		</div>
	)
}
`
	outBytes, err := CompileSource(src, opts)
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(outBytes)

	if _, parseErr := parser.ParseFile(token.NewFileSet(), "", code, 0); parseErr != nil {
		t.Fatalf("compiled Go output failed go/parser.ParseFile: %v\n%s", parseErr, code)
	}

	for _, want := range []string{
		`if __n, __err := strconv.Atoi(v); __err == nil {
				qty = __n
			}`,
		`if __n, __err := strconv.Atoi(v); __err == nil {
				offset = __n
			}`,
		`if __n, __err := strconv.Atoi(v); __err == nil {
				count = __n
			}`,
		`if __n, __err := strconv.ParseInt(v, 10, 64); __err == nil {
				total = __n
			}`,
		`if __n, __err := strconv.ParseInt(v, 10, 64); __err == nil {
				big = __n
			}`,
		`if __f, __err := strconv.ParseFloat(v, 64); __err == nil && !math.IsNaN(__f) && !math.IsInf(__f, 0) {
				volume = __f
			}`,
		`if __f, __err := strconv.ParseFloat(v, 64); __err == nil && !math.IsNaN(__f) && !math.IsInf(__f, 0) {
				price = __f
			}`,
		`if __f, __err := strconv.ParseFloat(v, 64); __err == nil && !math.IsNaN(__f) && !math.IsInf(__f, 0) {
				ratio = __f
			}`,
		`func(v string) { name = v }`,
		`func(v string) { agree = (v == "true") }`,
		`goxrt.WriteAttr(w, "value", qty)`,
		`goxrt.WriteAttr(w, "value", volume)`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("expected %q in compiled code:\n%s", want, code)
		}
	}
	if n := strings.Count(code, `"strconv"`); n != 1 {
		t.Fatalf("expected exactly one strconv import, got %d:\n%s", n, code)
	}
	if n := strings.Count(code, `"math"`); n != 1 {
		t.Fatalf("expected exactly one math import, got %d:\n%s", n, code)
	}

	// String and bool bindings must not pull in strconv or math.
	plain := `mod app

export component App() {
	state name = ""
	state agree = false
	return (
		<div>
			<input bind={name} />
			<input type="checkbox" bind={agree} />
		</div>
	)
}
`
	plainBytes, err := CompileSource(plain, opts)
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	if strings.Contains(string(plainBytes), `"strconv"`) || strings.Contains(string(plainBytes), `"math"`) {
		t.Fatalf("string/bool binds must not import strconv or math:\n%s", plainBytes)
	}
}

func TestKeyAndFocusEventCodegen(t *testing.T) {
	opts := DefaultOptions()
	opts.SourceFile = "App.gox"

	src := `mod app

export component App() {
	state lastKey = ""
	state focused = false

	onRelease := func() {
		lastKey = "released"
	}

	return (
		<div>
			<input onKeyDown={(key string) => lastKey = key} onKeyUp={onRelease} onFocus={() => focused = true} onBlur={() => focused = false} />
			<input onKeyDown={@js(console.log("down"))} onFocus={@js(console.log("focus"))} />
		</div>
	)
}
`
	outBytes, err := CompileSource(src, opts)
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(outBytes)

	if _, parseErr := parser.ParseFile(token.NewFileSet(), "", code, 0); parseErr != nil {
		t.Fatalf("compiled Go output failed go/parser.ParseFile: %v\n%s", parseErr, code)
	}

	for _, want := range []string{
		`"data-gox-on-keydown"`,
		`"data-gox-on-keyup"`,
		`"data-gox-on-focus"`,
		`"data-gox-on-blur"`,
		`key := ""`,
		`key = __v`,
		`lastKey = key`,
		`onRelease()`,
		`focused = true`,
		`focused = false`,
		`"data-gox-js-keydown"`,
		`"data-gox-js-focus"`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("expected %q in compiled code:\n%s", want, code)
		}
	}
}

func TestBindRegistersBinderInRenderPath(t *testing.T) {
	opts := DefaultOptions()
	opts.SourceFile = "App.gox"

	src := `mod app

export component App() {
	state show = false
	state secret = ""
	state tags = []string{"a", "b"}
	state note = ""

	return (
		<div>
			<input type="checkbox" bind:live={show} />
			@go(
				if show {
					<input bind={secret} />
				}
			)
			@go(
				for range tags {
					<input bind={note} />
				}
			)
		</div>
	)
}
`
	outBytes, err := CompileSource(src, opts)
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(outBytes)
	if _, parseErr := parser.ParseFile(token.NewFileSet(), "", code, 0); parseErr != nil {
		t.Fatalf("compiled Go output failed go/parser.ParseFile: %v\n%s", parseErr, code)
	}

	renderIdx := strings.Index(code, "comp.render = func(w io.Writer) error {")
	if renderIdx == -1 {
		t.Fatalf("missing render closure:\n%s", code)
	}
	for _, name := range []string{"show", "secret", "note"} {
		reg := fmt.Sprintf("ctx.RegisterBinder(%q, ", name)
		if n := strings.Count(code, reg); n != 1 {
			t.Fatalf("expected exactly one %s, got %d:\n%s", reg, n, code)
		}
		regIdx := strings.Index(code, reg)
		attrIdx := strings.Index(code, fmt.Sprintf("goxrt.WriteAttr(w, \"data-gox-bind\", %q)", name))
		// The binder is registered during render, right where its input is emitted, not once in the constructor.
		if regIdx < renderIdx || attrIdx == -1 || regIdx > attrIdx {
			t.Fatalf("expected %s inside the render closure before its data-gox-bind attr:\n%s", reg, code)
		}
	}
	// The hidden-able binder must live inside the conditional branch that renders its input.
	ifIdx := strings.Index(code[renderIdx:], "if show {")
	if ifIdx == -1 || renderIdx+ifIdx > strings.Index(code, `ctx.RegisterBinder("secret", `) {
		t.Fatalf("expected secret binder inside the if show branch:\n%s", code)
	}
	forIdx := strings.Index(code[renderIdx:], "for range tags {")
	if forIdx == -1 || renderIdx+forIdx > strings.Index(code, `ctx.RegisterBinder("note", `) {
		t.Fatalf("expected note binder inside the loop body:\n%s", code)
	}
	// Binding a non-state expression still registers no binder.
	nonState := `mod app

export component App(label string) {
	return <input bind={label} />
}
`
	nonStateBytes, err := CompileSource(nonState, opts)
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	if strings.Contains(string(nonStateBytes), "RegisterBinder") {
		t.Fatalf("non-state bind must not register a binder:\n%s", nonStateBytes)
	}
}

func TestCompileFlowAndDerivedFlow(t *testing.T) {
	opts := DefaultOptions()
	opts.SourceFile = "App.gox"

	src := `mod app

import (
	"fmt"
	"govex/flow"
)

type Store struct {
	Items []string
	Total int
}

var cartDef = flow.Define("cart", Store{Total: 10})
var countDef = flow.Derived(cartDef, func(s Store) int { return len(s.Items) })

export component App() {
	flow cart = cartDef
	derived flow count = countDef
	derived summary = fmt.Sprintf("%d items", count)

	return (
		<div>
			<span>{summary} - {cart.Data.Total}</span>
			<button type="button" onClick={() => cart.Ctrl.Mutate(func(s *Store) { s.Total += 5 })}>+5</button>
		</div>
	)
}
`
	outBytes, err := CompileSource(src, opts)
	if err != nil {
		t.Fatalf("CompileSource failed: %v", err)
	}
	code := string(outBytes)

	if _, parseErr := parser.ParseFile(token.NewFileSet(), "", code, 0); parseErr != nil {
		t.Fatalf("compiled Go failed go/parser.ParseFile: %v\n%s", parseErr, code)
	}

	for _, want := range []string{
		`"github.com/newoxanamerym/GoVex/pkg/flow"`,
		`cart := (cartDef).Use(ctx)`,
		`__flow_count := (countDef).Use(ctx)`,
		`count := __flow_count.Data`,
		`cart.Sync()`,
		`__flow_count.Sync()`,
		`count = __flow_count.Data`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("expected %q in compiled code:\n%s", want, code)
		}
	}

	// Verify W033 lint catches stale mount-time read of a flow handle or derived flow
	staleSrc := `mod app

import "govex/flow"

var numDef = flow.Define("n", 1)

export component App() {
	flow num = numDef
	staleCopy := num.Data
	return <div>{staleCopy}</div>
}
`
	astFile, err := goxparser.Parse(staleSrc)
	if err != nil {
		t.Fatal(err)
	}
	warnings := Lint(astFile, opts)
	if !warnings.ContainsCode("W033") {
		t.Fatalf("expected W033 lint warning for mount-time flow read, got: %+v", warnings)
	}
}
