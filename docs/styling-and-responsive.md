# Styling and Responsive Design

GoVex provides four styling mechanisms, led by `govex/styles` — a typed, pure-Go styling system that compiles responsive breakpoints, pseudo-states, dark mode, and CSS container queries into native CSS with **zero JavaScript overhead**.

---

## Styling Approaches

1. **Typed Go styles (`import "govex/styles"`)**: Compose reusable, type-checked `styles.Style` structs directly in Go.
2. **Scoped CSS blocks (`@style(...)`)**: Embed plain CSS inside any `.gox` component or file header.
3. **External stylesheets (`from "css" use "app.css"`)**: Load `.css` files declared via `_mod.gox` aliases.
4. **Standard HTML `class="..."`**: Use any external or utility CSS class names normally.

> [!TIP]
> **Modularize styles as apps grow:** Keeping large `styles.Style{...}` definitions or long CSS blocks inside every `.gox` component quickly hurts readability. Prefer placing shared design tokens and `styles.Style` definitions in a dedicated Go package (`core/theme/styles.go`, as scaffolded by `govex init`) or importing external stylesheets via `from "css" use "app.css"`. See [Sharing Styles Across Components](#sharing-styles-across-gox-components-via-a-go-package) below.

---

## Responsive by Design (`govex/styles`)

When a `styles.Style` contains only static declarations, GoVex writes a plain inline `style="..."` attribute.

When a style defines any responsive rule, interactive state, dark-mode override, or container query (`HasRules() == true`), Vex and `pkg/runtime` automatically:

1. Compile all rules deterministically into a hashed class (`gx-<8-hex-chars>`) using SHA-256 (`CompileClass()`).
2. Emit `class="... gx-xxxxxxxx"` (merging cleanly with any existing `class` attribute and omitting inline `style` so CSS cascade overrides work cleanly).
3. Register the deduplicated stylesheet rules once per render pass and inject them into `<style id="gox-dynamic-styles">` during SSR and WebSocket DOM patches.

### Layout, Positioning, and Motion Fields

These typed `string` fields cover common layout and animation properties that previously needed `Extra`. Empty fields are skipped. They work the same way inside `Sm`/`Md`/`Lg`/`Xl`, `Hover`/`Focus`/`Active`, `Dark`, `ReducedMotion`, `Container`, and `Keyframes` steps, and `Merge` overrides them like any other field.

| Field | CSS property |
| --- | --- |
| `Position` | `position` |
| `Inset` | `inset` |
| `Top`, `Right`, `Bottom`, `Left` | `top`, `right`, `bottom`, `left` |
| `ZIndex` | `z-index` |
| `Overflow` | `overflow` |
| `BoxSizing` | `box-sizing` |
| `Transform` | `transform` |
| `Animation` | `animation` |

`Style.CSS()` writes typed fields in a fixed order: `Inset` comes before `Top`/`Right`/`Bottom`/`Left`, so a side set together with `Inset` overrides that side. `Extra` entries are written last, so an `Extra` key with the same property name still wins.

```go
stickyHeader := styles.Style{
    Position:  "sticky",
    Top:       "0",
    ZIndex:    "10",
    BoxSizing: "border-box",
    Overflow:  "hidden",
    Md:        &styles.Style{Position: "static"},
    Hover:     &styles.Style{Transform: "translateY(-1px)"},
}
```

### Breakpoints, States, Dark Mode, and Container Queries

| Field | Generated CSS Target |
| --- | --- |
| `Sm *Style` | `@media (min-width: 640px) { .gx-... { ... } }` |
| `Md *Style` | `@media (min-width: 768px) { .gx-... { ... } }` |
| `Lg *Style` | `@media (min-width: 1024px) { .gx-... { ... } }` |
| `Xl *Style` | `@media (min-width: 1280px) { .gx-... { ... } }` |
| `Hover *Style` | `.gx-...:hover { ... }` |
| `Focus *Style` | `.gx-...:focus { ... }` |
| `Active *Style` | `.gx-...:active { ... }` |
| `Dark *Style` | `body.dark .gx-... { ... }` |
| `ReducedMotion *Style` | `@media (prefers-reduced-motion: reduce) { .gx-... { ... } }` |
| `Keyframes []Keyframes` | `@keyframes <name> { ... }` (deduplicated once per render pass) |
| `Container map[string]*Style` | `@container (min-width: ...) { .gx-... { ... } }` |

### Example

```go
cardContainer := styles.ContainerBox("card")

gridStyle := styles.AutoGrid("240px", styles.Px(16)).Merge(styles.Style{
    Padding: styles.Px(12),
    Md:      &styles.Style{Padding: styles.Px(24)},
    Lg:      &styles.Style{Padding: styles.Px(32)},
    Hover:   &styles.Style{Shadow: "0 10px 24px rgba(0, 0, 0, 0.08)"},
    Dark:    &styles.Style{Bg: styles.Colors.Gray900, Color: styles.Colors.White},
    Container: map[string]*styles.Style{
        "card 480px": {FlexDirection: "row"},
    },
})

headlineStyle := styles.Style{
    FontSize: styles.Fluid("1.5rem", "3vw", "2.75rem"),
}

layoutStyle := styles.Stack(styles.Px(16)) // column on mobile, row from md (768px)
```

---

## Built-in Helpers Reference

- **Layout helpers**:
  - `AutoGrid(minColWidth, gap string) Style` — generates `grid-template-columns: repeat(auto-fit, minmax(minColWidth, 1fr))`.
  - `Stack(gap string, fromBreakpoint ...string) Style` — vertical flex column by default, switching to row at `"sm"`, `"md"` (default), `"lg"`, or `"xl"`.
  - `Row(gap string) Style` — wrapping horizontal flex container.
  - `Col(gap string) Style` — vertical flex container.
  - `ContainerBox(name ...string) Style` — sets `container-type: inline-size` (and optional `container-name`).
- **Fluid & unit helpers**:
  - `Fluid(min, preferred, max string) string` — `clamp(min, preferred, max)`.
  - `Px(n int)`, `Rem(n float64)`, `Pct(n float64)`.
  - `EdgeAll(v string)`, `EdgeXY(vertical, horizontal string)`, `Border(widthPx int, color string)`.
- **Composition**:
  - `base.Merge(override Style) Style` — copy-with composition that recursively merges sub-styles (`Sm`, `Md`, `Lg`, `Xl`, `Hover`, `Focus`, `Active`, `Dark`, `Container`, and `Extra`).
- **Palette**: `styles.Colors` (`White`, `Black`, `Gray50`–`Gray900`, `Blue500`, `Blue600`, `Green600`, `Red600`).
- **Animations & accessibility**:
  - `DefineKeyframes(name string, steps map[string]Style) Keyframes`: defines a named `@keyframes` rule whose step selectors (`"from"`, `"to"`, `"0%"`, `"50%"`, `"100%"`) are sorted deterministically.
  - `ReducedMotionNone() *Style`: returns `&Style{Extra: map[string]string{"animation": "none !important", "transition": "none !important"}}` for `Style.ReducedMotion`.
- **Escape hatch**: `Extra map[string]string` accepts any standard CSS property name/value pair not covered by a typed field.

---

## Animations (`@keyframes`) and Reduced Motion

Attach `Keyframes` and `ReducedMotion` directly to any `styles.Style` so animation definitions live alongside your Go styles (no `@style(...)` block needed in `.gox` files). `pkg/runtime` deduplicates each `@keyframes` rule by name per render pass:

```go
var RiseKeyframes = styles.DefineKeyframes("dm-rise", map[string]styles.Style{
    "from": {Opacity: "0", Transform: "translateY(12px)"},
    "to":   {Opacity: "1", Transform: "none"},
})

var AnimatedCard = styles.Style{
    Padding:       styles.Px(20),
    Animation:     "dm-rise .4s ease both",
    Keyframes:     []styles.Keyframes{RiseKeyframes},
    ReducedMotion: styles.ReducedMotionNone(),
}
```

---

## Connection State Banners (`data-gox-state`)

`#gox-root` carries the live WebSocket state in `data-gox-state`:

| Value | When |
|---|---|
| `connecting` | Server-rendered default, and the first connection attempt |
| `connected` | The socket is open |
| `reconnecting` | The socket closed after it had connected; `client.js` is retrying with jittered backoff |

An offline banner needs no JavaScript:

```css
.offline-banner { display: none; }
#gox-root[data-gox-state="reconnecting"] .offline-banner { display: block; }
```

Each change is also announced on `window`, for code that needs to react:

```js
window.addEventListener("gox:connection", (ev) => console.log(ev.detail.state));
```

## Sharing Styles Across `.gox` Components via a Go Package

You can centralize reusable `styles.Style` values, `Keyframes`, and helper functions in a plain Go package and import them from multiple `.gox` components.

### 1. Project layout and root `go.mod`

```text
myapp/
├── go.mod
├── _mod.gox
└── core/
    ├── App.gox
    ├── components/
    │   └── Card.gox
    └── theme/
        └── theme.go
```

`go.mod` at the project root declares your module path and minimum Go version (Go 1.22+):

```go
module myapp

go 1.22
```

> **Important:** The `"govex/styles"` and `"gox/styles"` shorthands only work inside `.gox` files (Vex rewrites them during transpilation). Plain `.go` files must use the real Go module path `"github.com/newoxanamerym/GoVex/pkg/styles"`. If your package itself is named `package styles`, alias the import as `goxstyles "github.com/newoxanamerym/GoVex/pkg/styles"`.

### 2. Shared Go styles package (`core/theme/theme.go`)

```go
package theme

import (
    goxstyles "github.com/newoxanamerym/GoVex/pkg/styles"
)

var FadeIn = goxstyles.DefineKeyframes("fade-in", map[string]goxstyles.Style{
    "from": {Opacity: "0"},
    "to":   {Opacity: "1"},
})

var Surface = goxstyles.Style{
    Padding:       goxstyles.Px(20),
    Radius:        goxstyles.Px(10),
    Bg:            goxstyles.Colors.White,
    Border:        goxstyles.Border(1, goxstyles.Colors.Gray200),
    Animation:     "fade-in .3s ease both",
    Keyframes:     []goxstyles.Keyframes{FadeIn},
    ReducedMotion: goxstyles.ReducedMotionNone(),
    Dark:          &goxstyles.Style{Bg: goxstyles.Colors.Gray900, Color: goxstyles.Colors.White},
}

func Badge(bg string) goxstyles.Style {
    return goxstyles.Style{
        Padding: goxstyles.EdgeXY(goxstyles.Px(4), goxstyles.Px(10)),
        Radius:  "99px",
        Bg:      bg,
        Color:   goxstyles.Colors.White,
    }
}
```

### 3. Importing from multiple `.gox` components

`_mod.gox`:

```text
map {
    root -> "./core/App.gox"
    ui   -> "./core/components/"
}
```

`core/components/Card.gox`:

```go
mod ui

import "myapp/core/theme"

export component Card(title string) {
    return (
        <article style={theme.Surface}>
            <h2>{title}</h2>
            <span style={theme.Badge(theme.Surface.Bg)}>Live</span>
        </article>
    )
}
```

`core/App.gox`:

```go
mod app

from "ui" use { Card }
import "myapp/core/theme"

export component App() {
    return (
        <main style={theme.Surface}>
            <Card title="Shared styles" />
        </main>
    )
}
```

### 4. How GoVex resolves the SDK (no manual `replace` or `go mod tidy`)

When `govex build` or `govex dev` runs on a project whose `.go` packages import `github.com/newoxanamerym/GoVex/pkg/...`:

1. GoVex extracts its embedded SDK into `.gox/_sdk/` (with `go 1.22` in `.gox/_sdk/go.mod`) and generates `.gox/go.mod` pointing both to `./_sdk` and to your root project module.
2. GoVex writes a managed root `go.work` linking `.` and `./.gox/_sdk` (unless you already maintain a custom `go.work`). That lets `go vet`, `go test`, and `gopls` in your editor resolve `github.com/newoxanamerym/GoVex/pkg/styles` offline with zero manual `replace` directives and without running `go mod tidy` inside `.gox/`.

### 5. Verify the project

```bash
govex build . -o dist/myapp
go vet ./...
go test ./...
```
