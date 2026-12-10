package vex

import (
	"bytes"
	"fmt"
	"go/format"
	goparser "go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"github.com/newoxanamerym/GoVex/internal/diag"
	"github.com/newoxanamerym/GoVex/internal/modfile"
	"github.com/newoxanamerym/GoVex/internal/parser"
)

const (
	RuntimeImportPath = "github.com/newoxanamerym/GoVex/pkg/runtime"
	RouterImportPath  = "github.com/newoxanamerym/GoVex/pkg/router"
)

// Options configures Vex compilation behavior.
type Options struct {
	// PackageName overrides the `mod <name>` package declaration if non-empty.
	PackageName string
	// Format runs go/format on the generated Go source (default true when using DefaultOptions).
	Format bool
	// SourceFile is the path of the .gox file being compiled (for diagnostics and E030 checks).
	SourceFile string
	// SourceDir is the directory of the .gox file (used to resolve relative `.css` imports).
	SourceDir string
	// ModFile is the optional parsed `_mod.gox` / `_mods.gox` for resolving `from "..." use ...`.
	ModFile *modfile.ModFile
	// GenModule is the Go module path prefix for generated `.gox` packages (e.g. "__gox_internal__").
	GenModule string
	// UserModule is the user's root `go.mod` module path (for resolving Go packages).
	UserModule string
	// ProjectDir is the root directory of the GoX project.
	ProjectDir string
}

// DefaultOptions returns the default Vex compiler options.
func DefaultOptions() Options {
	return Options{Format: true}
}

// Compile compiles a parsed .gox AST File into Go source code.
func Compile(file *parser.File, opts Options) ([]byte, error) {
	c := &compiler{
		file: file,
		opts: opts,
	}
	return c.compile()
}

// CompileSource parses and compiles .gox source code into Go source code.
func CompileSource(src string, opts Options) ([]byte, error) {
	astFile, err := parser.Parse(src)
	if err != nil {
		return nil, fmt.Errorf("vex parse: %w", err)
	}
	return Compile(astFile, opts)
}

// CompileFile reads a .gox file, compiles it with Vex, and writes `<name>_gox.go` into outDir/<pkg>/.
// Returns the path to the generated .go file.
func CompileFile(srcPath, outDir string, opts Options) (string, error) {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", fmt.Errorf("vex read %s: %w", srcPath, err)
	}
	astFile, err := parser.Parse(string(data))
	if err != nil {
		return "", fmt.Errorf("vex parse %s: %w", srcPath, err)
	}

	if opts.SourceFile == "" {
		opts.SourceFile = srcPath
	}
	if opts.SourceDir == "" {
		opts.SourceDir = filepath.Dir(srcPath)
	}
	pkgName := opts.PackageName
	if pkgName == "" {
		pkgName = EffectiveModuleName(srcPath, astFile.Module, opts.ModFile)
		opts.PackageName = pkgName
	}

	outBytes, err := Compile(astFile, opts)
	if err != nil {
		return "", fmt.Errorf("vex compile %s: %w", srcPath, err)
	}

	base := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
	// Strip leading underscore in generated Go filenames (e.g. `_app.gox` -> `app_gox.go`)
	// because Go treats `*_test.go` specially and `_` prefixes are unnecessary in gen/.
	base = strings.TrimLeft(base, "_")
	if base == "" {
		base = "app"
	}
	targetDir := filepath.Join(outDir, pkgName)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", fmt.Errorf("vex mkdir %s: %w", targetDir, err)
	}

	targetPath := filepath.Join(targetDir, strings.ToLower(base)+"_gox.go")
	if err := os.WriteFile(targetPath, outBytes, 0o644); err != nil {
		return "", fmt.Errorf("vex write %s: %w", targetPath, err)
	}
	return targetPath, nil
}

type compiler struct {
	file              *parser.File
	opts              Options
	buf               bytes.Buffer
	usesFmt           bool
	usesIO            bool
	usesRuntime       bool
	usesRouter        bool
	usesStrconv       bool
	usesMath          bool
	routerImportAlias string
	evtCounter        int
	childCounter      int
	boundFields       map[string]bool
	boolStates        map[string]bool
	numericStates     map[string]string // bound state name -> "int" | "int64" | "float64"
	resolvedImports   []resolvedGoxImport
	resolvedCSSFiles  []string
	compSymbols       map[string]string            // Named JSX Tag -> Go ctor call, e.g. "Header" -> "ui.NewHeader"
	compParams        map[string][]parser.Param    // Named JSX Tag / local component -> declared Go params
	routeSymbols      map[string]string            // Named Route -> Go builder func, e.g. "AdminRoutes" -> "admin.AdminRoutes"
	nsModules         map[string]*scannedGoxModule // Namespace alias -> scanned module info (for `<ui.Header />`)
}

func (c *compiler) compile() ([]byte, error) {
	pkgName := c.file.Module
	if c.opts.PackageName != "" {
		pkgName = c.opts.PackageName
	}
	if pkgName == "__route__" {
		pkgName = EffectiveModuleName(c.opts.SourceFile, pkgName, c.opts.ModFile)
	}

	c.compSymbols = make(map[string]string)
	c.compParams = make(map[string][]parser.Param)
	c.routeSymbols = make(map[string]string)
	c.nsModules = make(map[string]*scannedGoxModule)
	if err := c.validateAndResolveImports(); err != nil {
		return nil, err
	}

	// Validate top-level Go declarations (type, const, var, func) before code generation
	if err := c.validateTopLevelGoDecls(); err != nil {
		return nil, err
	}

	// Render components and routes into a body buffer first so we know which stdlib imports are needed (e.g. fmt, strconv).
	var body bytes.Buffer
	if c.file.App != nil {
		c.buf.Reset()
		if err := c.emitAppConfig(c.file.App); err != nil {
			return nil, err
		}
		body.Write(c.buf.Bytes())
		body.WriteByte('\n')
	}

	for _, rb := range c.file.Routes {
		c.buf.Reset()
		if err := c.emitRouteBlock(rb); err != nil {
			return nil, err
		}
		body.Write(c.buf.Bytes())
		body.WriteByte('\n')
	}

	for _, comp := range c.file.Components {
		c.buf.Reset()
		c.evtCounter = 0
		c.childCounter = 0
		c.boundFields = make(map[string]bool)
		c.boolStates = make(map[string]bool)
		c.numericStates = make(map[string]string)
		if err := c.emitComponent(comp); err != nil {
			return nil, err
		}
		body.Write(c.buf.Bytes())
		body.WriteByte('\n')
	}
	c.buf.Reset()

	// Emit file header & imports
	c.buf.WriteString("// Code generated by Vex (GoVex compiler). DO NOT EDIT.\n\n")
	fmt.Fprintf(&c.buf, "package %s\n\n", pkgName)

	c.emitImports()
	for _, decl := range c.file.GoDecls {
		c.buf.WriteString(decl.Code)
		c.buf.WriteString("\n\n")
	}
	c.buf.Write(body.Bytes())

	raw := c.buf.Bytes()
	if !c.opts.Format {
		return raw, nil
	}

	formatted, err := format.Source(raw)
	if err != nil {
		return raw, fmt.Errorf("vex format generated Go: %w\n--- generated ---\n%s", err, string(raw))
	}
	return formatted, nil
}

func (c *compiler) validateTopLevelGoDecls() error {
	if len(c.file.GoDecls) == 0 {
		return nil
	}
	var errs diag.List
	fset := token.NewFileSet()
	for _, decl := range c.file.GoDecls {
		src := "package _\n" + decl.Code + "\n"
		if _, err := goparser.ParseFile(fset, "", src, 0); err != nil {
			if el, ok := err.(scanner.ErrorList); ok {
				for _, e := range el {
					mappedLine := decl.Line + e.Pos.Line - 2
					if mappedLine < decl.Line {
						mappedLine = decl.Line
					}
					errs = append(errs, diag.Diagnostic{
						File:     c.diagFile(),
						Line:     mappedLine,
						Col:      e.Pos.Column,
						Code:     "E005",
						Severity: diag.Error,
						Message:  e.Msg,
					})
				}
			} else {
				errs = append(errs, diag.Diagnostic{
					File:     c.diagFile(),
					Line:     decl.Line,
					Code:     "E005",
					Severity: diag.Error,
					Message:  err.Error(),
				})
			}
		}
	}
	if errs.HasErrors() {
		return errs
	}
	return nil
}

func (c *compiler) diagFile() string {
	if c.opts.SourceFile != "" {
		return filepath.Base(c.opts.SourceFile)
	}
	return c.file.Module + ".gox"
}
