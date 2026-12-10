package vex

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/newoxanamerym/GoVex/internal/diag"
	"github.com/newoxanamerym/GoVex/internal/parser"
)

type resolvedGoxImport struct {
	Alias string
	Path  string
}

func (c *compiler) emitImports() {
	seen := make(map[string]bool)
	c.buf.WriteString("import (\n")
	if len(c.file.Components) > 0 || c.usesIO {
		c.buf.WriteString("\t\"io\"\n")
		seen["io|io"] = true
	}

	if c.usesFmt {
		c.buf.WriteString("\t\"fmt\"\n")
		seen["fmt|fmt"] = true
	}

	if c.usesStrconv {
		c.buf.WriteString("\t\"strconv\"\n")
		seen["strconv|strconv"] = true
	}

	if c.usesMath {
		c.buf.WriteString("\t\"math\"\n")
		seen["math|math"] = true
	}

	if len(c.file.Components) > 0 || c.usesRuntime || len(c.file.Routes) > 0 {
		fmt.Fprintf(&c.buf, "\tgoxrt %q\n", RuntimeImportPath)
		seen["goxrt|"+RuntimeImportPath] = true
	}

	if (c.usesRouter || len(c.file.Routes) > 0) && c.routerImportAlias == "" {
		fmt.Fprintf(&c.buf, "\tgoxrouter %q\n", RouterImportPath)
		seen["goxrouter|"+RouterImportPath] = true
	}

	for _, imp := range c.resolvedImports {
		key := imp.Alias + "|" + imp.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		if imp.Alias != "" {
			fmt.Fprintf(&c.buf, "\t%s %q\n", imp.Alias, imp.Path)
		} else {
			fmt.Fprintf(&c.buf, "\t%q\n", imp.Path)
		}
	}

	for _, imp := range c.file.GoImports {
		resolvedPath := resolveBuiltinImport(imp.Path)
		aliasKey := imp.Alias
		if aliasKey == "" {
			aliasKey = path.Base(resolvedPath)
		}
		key := aliasKey + "|" + resolvedPath
		if seen[key] {
			continue
		}
		seen[key] = true
		if imp.Alias != "" {
			fmt.Fprintf(&c.buf, "\t%s %q\n", imp.Alias, resolvedPath)
		} else {
			fmt.Fprintf(&c.buf, "\t%q\n", resolvedPath)
		}
	}
	c.buf.WriteString(")\n\n")
}

// ResolveBuiltinImport maps ergonomic `govex/*` / `gox/*` shorthand imports to the GoVex module packages.
// Returns the resolved module import path and true if path was a recognized shorthand alias.
func ResolveBuiltinImport(path string) (string, bool) {
	switch path {
	case "govex/styles", "govex/pkg/styles", "gox/styles", "gox/pkg/styles":
		return "github.com/newoxanamerym/GoVex/pkg/styles", true
	case "govex/runtime", "govex/pkg/runtime", "gox/runtime", "gox/pkg/runtime":
		return "github.com/newoxanamerym/GoVex/pkg/runtime", true
	case "govex/server", "govex/pkg/server", "gox/server", "gox/pkg/server":
		return "github.com/newoxanamerym/GoVex/pkg/server", true
	case "govex/router", "govex/pkg/router", "gox/router", "gox/pkg/router":
		return "github.com/newoxanamerym/GoVex/pkg/router", true
	case "govex/flow", "govex/pkg/flow", "gox/flow", "gox/pkg/flow":
		return "github.com/newoxanamerym/GoVex/pkg/flow", true
	default:
		return path, false
	}
}

func resolveBuiltinImport(path string) string {
	resolved, _ := ResolveBuiltinImport(path)
	return resolved
}

// validateAndResolveImports enforces Vex validation rules:
//   - E001: unknown alias in `from "..." use ...` (with available aliases + Levenshtein hint)
//   - E002: _mod.gox alias used inside standard Go `import (...)`
//   - E003: CSS or relative import inside standard Go `import (...)` / `import "..."`
//   - E004: invalid or missing `.css` file in `from "..." use "<file>.css"`
//   - E030: `mod <name>` mismatch with directory alias in _mod.gox
//   - E031: component not exported by target GoX module
//   - E032: import cycle between GoX modules
func (c *compiler) validateAndResolveImports() error {
	var errs diag.List

	c.registerSameModuleComponents()
	c.validateGoImports(&errs)

	if c.opts.ModFile == nil {
		if c.opts.SourceFile != "" && len(c.file.GoxImports) > 0 {
			for _, imp := range c.file.GoxImports {
				errs = append(errs, diag.Diagnostic{
					File:     c.diagFile(),
					Line:     imp.Line,
					Code:     "E001",
					Severity: diag.Error,
					Message:  fmt.Sprintf("unknown alias %q: no _mod.gox found in project", imp.From),
					Hints:    []string{fmt.Sprintf("create _mod.gox at project root with: map { %s -> \"./core/...\" }", imp.From)},
				})
			}
		}
		if errs.HasErrors() {
			return errs
		}
		return nil
	}

	c.validateGoImportAliases(&errs)
	c.validateModuleAliasMatch(&errs)

	// Rule 1 (E001) & Rule 4 (E031): Resolve `from "..." use ...`
	for _, imp := range c.file.GoxImports {
		targetPath, err := c.opts.ModFile.Resolve(imp.From)
		if err != nil {
			aliases := c.opts.ModFile.AliasNames()
			hints := []string{"available aliases: " + strings.Join(aliases, ", ")}
			base := strings.SplitN(imp.From, "/", 2)[0]
			if suggestion := diag.DidYouMean(base, aliases); suggestion != "" {
				hints = append(hints, fmt.Sprintf("did you mean %q?", suggestion))
			}
			errs = append(errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     imp.Line,
				Code:     "E001",
				Severity: diag.Error,
				Message:  fmt.Sprintf("unknown alias %q in %s", imp.From, c.opts.ModFile.FileName),
				Hints:    hints,
			})
			continue
		}

		if imp.IsCSS {
			c.resolveCSSImport(imp, targetPath, &errs)
			continue
		}

		modules := scanGoxModules(targetPath, c.opts.ModFile)
		if len(modules) == 0 {
			errs = append(errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     imp.Line,
				Code:     "E001",
				Severity: diag.Error,
				Message:  fmt.Sprintf("no .gox module found in %q (%s)", imp.From, targetPath),
				Hints:    []string{"for pure Go packages, use standard Go `import (...)`"},
			})
			continue
		}

		if imp.IsNamed {
			c.resolveNamedGoxImport(imp, modules, &errs)
			continue
		}

		c.resolveNamespaceGoxImport(imp, targetPath, modules, &errs)
	}

	// Rule 4 (E032): Detect import cycles across GoX modules
	if cycle := detectImportCycle(c.file, c.opts.ModFile); len(cycle) > 0 {
		errs = append(errs, diag.Diagnostic{
			File:     c.diagFile(),
			Line:     1,
			Code:     "E032",
			Severity: diag.Error,
			Message:  "import cycle: " + strings.Join(cycle, " → "),
		})
	}

	if errs.HasErrors() {
		return errs
	}
	return nil
}

// registerSameModuleComponents registers components and routes in the current file and sibling .gox files in SourceDir.
func (c *compiler) registerSameModuleComponents() {
	sameModCtor := func(name string, exported bool) string {
		if exported {
			return "New" + name
		}
		return "new" + upperFirst(name)
	}
	for _, comp := range c.file.Components {
		c.compSymbols[comp.Name] = sameModCtor(comp.Name, comp.Exported)
		c.compParams[comp.Name] = comp.Params
	}
	for _, rb := range c.file.Routes {
		if rb.Name != "" {
			c.routeSymbols[rb.Name] = rb.Name
		}
	}
	if c.opts.SourceDir != "" {
		if mods := scanGoxModules(c.opts.SourceDir, c.opts.ModFile); len(mods) > 0 {
			eff := EffectiveModuleName(c.opts.SourceFile, c.file.Module, c.opts.ModFile)
			if sameMod, ok := mods[eff]; ok {
				for compName, info := range sameMod.Components {
					c.compSymbols[compName] = sameModCtor(compName, info.Exported)
					c.compParams[compName] = info.Params
				}
				for rName := range sameMod.Routes {
					c.routeSymbols[rName] = rName
				}
			}
		}
	}
}

// validateGoImports strictly reserves `import (...)` / `import "..."` for Go packages (rejects CSS & relative imports).
func (c *compiler) validateGoImports(errs *diag.List) {
	for _, goImp := range c.file.GoImports {
		if resolveBuiltinImport(goImp.Path) == RouterImportPath {
			alias := goImp.Alias
			if alias == "" {
				alias = "router"
			}
			c.routerImportAlias = alias
		}
		lower := strings.ToLower(goImp.Path)
		if strings.HasSuffix(lower, ".css") {
			*errs = append(*errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     goImp.Line,
				Code:     "E003",
				Severity: diag.Error,
				Message:  fmt.Sprintf("CSS file %q cannot be imported via Go import", goImp.Path),
				Hints:    []string{fmt.Sprintf("declare an alias in _mod.gox and use: from \"css\" use %q", filepath.Base(goImp.Path))},
			})
		} else if strings.HasPrefix(goImp.Path, "./") || strings.HasPrefix(goImp.Path, "../") {
			*errs = append(*errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     goImp.Line,
				Code:     "E003",
				Severity: diag.Error,
				Message:  fmt.Sprintf("relative import %q is not allowed in Go import", goImp.Path),
				Hints:    []string{"use a module path from go.mod for Go packages, or from \"<alias>\" use ... with _mod.gox for GoX/CSS files"},
			})
		}
	}
}

// validateGoImportAliases rejects _mod.gox aliases used inside Go `import (...)` (E002).
func (c *compiler) validateGoImportAliases(errs *diag.List) {
	for _, goImp := range c.file.GoImports {
		base := strings.SplitN(goImp.Path, "/", 2)[0]
		if _, isAlias := c.opts.ModFile.Aliases[base]; isAlias {
			*errs = append(*errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     goImp.Line,
				Code:     "E002",
				Severity: diag.Error,
				Message:  fmt.Sprintf("%q is a %s alias, not a Go package", goImp.Path, c.opts.ModFile.FileName),
				Hints:    []string{fmt.Sprintf("use: from %q use { ... }", goImp.Path)},
			})
		}
	}
}

// validateModuleAliasMatch checks if the current file resides in a mapped alias dir and its `mod` matches the alias (E030).
func (c *compiler) validateModuleAliasMatch(errs *diag.List) {
	if c.file.Module == "__app__" || c.file.Module == "__route__" {
		return
	}
	if c.opts.SourceFile != "" && c.opts.ModFile.RootDir != "" {
		if absSrcDir, err := filepath.Abs(filepath.Dir(c.opts.SourceFile)); err == nil {
			for _, entry := range c.opts.ModFile.Entries {
				if entry.Alias == "root" {
					continue
				}
				target, err := c.opts.ModFile.Resolve(entry.Alias)
				if err != nil {
					continue
				}
				if absTarget, err := filepath.Abs(target); err == nil && absSrcDir == absTarget {
					if c.file.Module != entry.Alias {
						*errs = append(*errs, diag.Diagnostic{
							File:     c.diagFile(),
							Line:     1,
							Code:     "E030",
							Severity: diag.Error,
							Message:  fmt.Sprintf("\"mod %s\" does not match alias %q (%s:%d)", c.file.Module, entry.Alias, c.opts.ModFile.FileName, entry.Line),
							Hints:    []string{fmt.Sprintf("change \"mod %s\" to \"mod %s\"", c.file.Module, entry.Alias)},
						})
					}
					break
				}
			}
		}
	}
}

// resolveCSSImport validates and resolves `.css` files in `from "<alias>" use "<file>.css"` (E004).
func (c *compiler) resolveCSSImport(imp parser.GoxImport, targetPath string, errs *diag.List) {
	for _, fileName := range imp.Files {
		if !strings.HasSuffix(strings.ToLower(fileName), ".css") {
			*errs = append(*errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     imp.Line,
				Code:     "E004",
				Severity: diag.Error,
				Message:  fmt.Sprintf("expected a .css file in from-use string import, got %q", fileName),
			})
			continue
		}
		if strings.Contains(fileName, "..") {
			*errs = append(*errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     imp.Line,
				Code:     "E004",
				Severity: diag.Error,
				Message:  fmt.Sprintf("invalid CSS path %q: path traversal is not allowed", fileName),
			})
			continue
		}
		var fullPath string
		if info, statErr := os.Stat(targetPath); statErr == nil && !info.IsDir() {
			if filepath.Base(targetPath) == fileName {
				fullPath = targetPath
			} else {
				fullPath = filepath.Join(filepath.Dir(targetPath), "__missing__")
			}
		} else {
			fullPath = filepath.Join(targetPath, filepath.FromSlash(fileName))
		}
		fi, statErr := os.Stat(fullPath)
		if statErr != nil || fi.IsDir() {
			var avail []string
			if info, err := os.Stat(targetPath); err == nil {
				if !info.IsDir() && strings.HasSuffix(strings.ToLower(targetPath), ".css") {
					avail = append(avail, filepath.Base(targetPath))
				} else if entries, err := os.ReadDir(targetPath); err == nil {
					for _, e := range entries {
						if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".css") {
							avail = append(avail, e.Name())
						}
					}
					sort.Strings(avail)
				}
			}
			var hints []string
			if len(avail) > 0 {
				hints = append(hints, "available stylesheets: "+strings.Join(avail, ", "))
				if suggestion := diag.DidYouMean(fileName, avail); suggestion != "" {
					hints = append(hints, fmt.Sprintf("did you mean %q?", suggestion))
				}
			}
			*errs = append(*errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     imp.Line,
				Code:     "E004",
				Severity: diag.Error,
				Message:  fmt.Sprintf("CSS file %q not found in alias %q (%s)", fileName, imp.From, targetPath),
				Hints:    hints,
			})
			continue
		}
		c.resolvedCSSFiles = append(c.resolvedCSSFiles, fullPath)
	}
}

// resolveNamedGoxImport resolves `from "<alias>" use { Comp [as Alias], ... }` imports (E031).
func (c *compiler) resolveNamedGoxImport(imp parser.GoxImport, modules map[string]*scannedGoxModule, errs *diag.List) {
	for _, item := range imp.Items {
		var foundMod string
		var foundParams []parser.Param
		var isRouteSymbol bool
		var unexported *scannedComp
		var unexportedRoute *scannedRoute
		var unexportedMod string

		for modName, modInfo := range modules {
			if compInfo, ok := modInfo.Components[item.Name]; ok {
				if compInfo.Exported {
					foundMod = modName
					foundParams = compInfo.Params
					break
				}
				cp := compInfo
				unexported = &cp
				unexportedMod = modName
			}
			if routeInfo, ok := modInfo.Routes[item.Name]; ok {
				if routeInfo.Exported {
					foundMod = modName
					isRouteSymbol = true
					break
				}
				cp := routeInfo
				unexportedRoute = &cp
				unexportedMod = modName
			}
		}

		if foundMod == "" {
			var hints []string
			modLabel := imp.From
			if unexported != nil {
				modLabel = unexportedMod
				hints = append(hints, fmt.Sprintf("add \"export\" before \"component %s\" (%s:%d)", item.Name, filepath.Base(unexported.File), unexported.Line))
			} else if unexportedRoute != nil {
				modLabel = unexportedMod
				hints = append(hints, fmt.Sprintf("add \"export\" before \"routes %s\" (%s:%d)", item.Name, filepath.Base(unexportedRoute.File), unexportedRoute.Line))
			}
			*errs = append(*errs, diag.Diagnostic{
				File:     c.diagFile(),
				Line:     imp.Line,
				Code:     "E031",
				Severity: diag.Error,
				Message:  fmt.Sprintf("%q is not exported by module %q", item.Name, modLabel),
				Hints:    hints,
			})
			continue
		}

		if c.opts.GenModule != "" {
			c.resolvedImports = append(c.resolvedImports, resolvedGoxImport{
				Alias: foundMod,
				Path:  c.opts.GenModule + "/gen/" + foundMod,
			})
			localName := item.Name
			if item.Alias != "" {
				localName = item.Alias
			}
			if isRouteSymbol {
				c.routeSymbols[localName] = foundMod + "." + item.Name
			} else {
				c.compSymbols[localName] = foundMod + ".New" + item.Name
				c.compParams[localName] = foundParams
			}
		}
	}
}

// resolveNamespaceGoxImport resolves default / module namespace imports `from "ui" use ui [as alias]` (E030/E031).
func (c *compiler) resolveNamespaceGoxImport(imp parser.GoxImport, targetPath string, modules map[string]*scannedGoxModule, errs *diag.List) {
	item := imp.Items[0]
	modInfo, ok := modules[item.Name]
	if !ok {
		*errs = append(*errs, diag.Diagnostic{
			File:     c.diagFile(),
			Line:     imp.Line,
			Code:     "E030",
			Severity: diag.Error,
			Message:  fmt.Sprintf("no GoX module \"mod %s\" found in %q (%s)", item.Name, imp.From, targetPath),
		})
		return
	}
	hasAnyExport := false
	for _, comp := range modInfo.Components {
		if comp.Exported {
			hasAnyExport = true
			break
		}
	}
	if !hasAnyExport {
		for _, rb := range modInfo.Routes {
			if rb.Exported {
				hasAnyExport = true
				break
			}
		}
	}
	if !hasAnyExport {
		*errs = append(*errs, diag.Diagnostic{
			File:     c.diagFile(),
			Line:     imp.Line,
			Code:     "E031",
			Severity: diag.Error,
			Message:  fmt.Sprintf("module %q has no exported components or routes", item.Name),
		})
		return
	}
	if c.opts.GenModule != "" {
		localAlias := item.Name
		if item.Alias != "" {
			localAlias = item.Alias
		}
		c.resolvedImports = append(c.resolvedImports, resolvedGoxImport{
			Alias: localAlias,
			Path:  c.opts.GenModule + "/gen/" + item.Name,
		})
		c.nsModules[localAlias] = modInfo
	}
}
