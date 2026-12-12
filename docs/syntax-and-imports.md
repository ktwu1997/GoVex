# Syntax and Imports

This document specifies `.gox` file structure, module imports, reactivity, the three `@` boundary directives, and compiler diagnostics.

---

## Anatomy of a `.gox` File

A `.gox` file is divided into four sections in top-to-bottom order:

```go
mod app

from "ui" use { Header, Badge }
from "css" use "app.css"

import (
    "strings"
    "myapp/core/services"
)

export component App() {
    // 1. Standard Go setup logic & state declarations
    state count = 0

    onInc := func() {
        count++
    }

    // 2. HTML/JSX return view
    return (
        <div>
            <Header title="GoX" />
            <button type="button" onClick={onInc}>Count: {count}</button>
        </div>
    )
}
```

1. **`mod <name>`**: Declares the Go package name for generated `.go` output.
2. **`from "<alias>" use ...`**: Imports GoX components or `.css` stylesheets using aliases defined in `_mod.gox`.
3. **`import (...)` / `import "..."`**: Standard Go package imports only.
4. **Top-level Go declarations (optional)**: Reusable `type`, `const`, `var`, and `func` declarations placed strictly after `from` and `import` (e.g. shared structs, helper functions, methods, and module-level `styles.Style` values).
5. **`export component Name(params...)` / `component Name(params...)`**: Component definitions containing standard Go logic, `state` declarations, event handlers, and a required `return (...)` view.

---

## Strict Import Separation

GoVex enforces a strict boundary between **Go packages** and **GoVex modules / CSS assets**:

### Go Imports (`import`)
Reserved strictly for Go packages (standard library packages, modules declared in `go.mod`, and `govex/styles`):

```go
import (
    "strings"
    "govex/styles"
    "myapp/core/services"
)
```

Relative paths (`./...`, `../...`), `_mod.gox` aliases, and `.css` paths inside `import` are rejected by Vex (`E002` / `E003`).

### `_mod.gox` Path Aliases
Declare project-local component and stylesheet directories in `_mod.gox` (or `_mods.gox`) at the project root:

```text
map {
    root -> "./core/App.gox"
    ui   -> "./core/components/"
    css  -> "./core/styles/"
}
```

### Importing GoX Components (`from`)

```go
// Named component imports (optional `as` alias)
from "ui" use { Header, Badge as StatusBadge }

// Module namespace import (`<ui.Header />`)
from "ui" use ui
```

Components living inside the **same directory and `mod <name>`** can call one another directly without a `from` import (e.g. `<Hero />` inside another `mod ui` file).

### Importing CSS Stylesheets (`from`)

```go
// Single stylesheet from the `css` alias in `_mod.gox`
from "css" use "app.css"

// Multiple stylesheets from the same alias
from "css" use { "reset.css", "theme.css" }
```

---

## State, Events, and Bindings

- **Reactive state**:
  ```go
  state items = store.List()
  state input string = ""
  ```
- **Derived state (`derived`)**:
  ```go
  state selected = 0
  derived selectedProject = projects[selected]
  derived summary string = selectedProject.Name + " (" + selectedProject.Status + ")"
  ```
  Ordinary Go variables declared in a component body (`:=`) run **once at mount**, whereas `derived` declarations are initialized at mount and **automatically recomputed at the start of every render** (while remaining accessible to both event handlers and JSX). Multiple `derived` declarations can chain onto earlier `state` or `derived` values in top-to-bottom order.
- **Decentralized global/session flows (`flow`, `derived flow`)**:
  ```go
  flow cart = store.Cart
  derived flow count = store.CartCount
  ```
  Subscribes any component without `<Provider>` or prop drilling using isolated `Data` / `Ctrl` / `Actions` namespaces. See [docs/flow-state.md](flow-state.md) for session-isolated, shared real-time, derived, and batched updates.
- **Two-way form binding (`bind` vs. `bind:live`)**:
  - **Buffered (`bind={input}`)**: default for standard forms. Syncs field values on `click` or `submit` with zero WebSocket traffic while typing.
  - **Live debounced (`bind:live={search}` / `bind:live:300={search}`)**: syncs automatically after typing pauses (default `150ms` debounce, or custom milliseconds), and syncs immediately on `change` for `<select>` and `bool` checkboxes (`<input type="checkbox" bind:live={onlyOpen} />`). Focused inputs preserve unsent edits and cursor position across in-flight server patches (`seq`/`ack` + `activeElement` guard).
  - **Value types**: `string` state binds the raw field value and `bool` state binds a checkbox's `checked`. `int`, `int64` and `float64` state (an explicit type such as `state total int64 = 0`, or an untyped literal such as `state qty = 1` / `state volume = 0.5`) is parsed with `strconv.Atoi` / `strconv.ParseInt` / `strconv.ParseFloat`. Input that does not parse, such as an empty field, a lone `-`, `2.5` for an `int`, or `NaN` / `Inf` for a `float64`, is ignored and the state keeps its last valid value.
  - **Only rendered inputs accept values**: like event handlers, a binding is registered when its input renders. A bound input left out of the latest render, such as one inside a false `@go(if ...)` branch, ignores values sent for it until it renders again. On a reconnect, recovered values are applied in rounds, so a recovered checkbox that reveals another bound input also restores that input.
  ```html
  <input bind:live={search} placeholder="Search..." />
  <input type="checkbox" bind:live={onlyOpen} />
  <input type="number" bind:live={qty} />
  <input type="range" min="0" max="1" step="0.05" bind:live={volume} />
  ```
- **Server-side handlers**:
  - Click & form submit: `<button type="button" onClick={onSave}>Save</button>`, `<button type="button" onClick={() => onToggle(task.ID)}>Toggle</button>`, `<form onSubmit={onSave}>...</form>`
  - Live input & change events: `<input onInput={(v) => query = v} />` (debounced `150ms`), `<select onChange={(v) => filter = v}>...</select>`, or zero-arg handlers (`onChange={onCategory}`).
  - Keyboard & focus events: `<input onKeyDown={(key string) => { if key == "Enter" { onSave() } }} />` receives the browser's `event.key` (`onKeyUp` too); `onFocus` / `onBlur` take zero-arg handlers and, like `focusin` / `focusout`, also fire when focus moves into or out of a child element.
- **Client-only events**:
  ```html
  <button type="button" onClick={@js(document.body.classList.toggle("dark"))}>Toggle Theme</button>
  ```
  Runs directly in the browser with zero WebSocket round-trip (`onClick`, `onInput`, `onChange`, etc. are all supported with `@js(...)`).

---

## The Three `@` Bridges

| Directive | Purpose | Example |
| --- | --- | --- |
| `@go(...)` | Embed native Go control flow (`for`, `if`, `switch`, local vars) inside HTML. | `@go(for _, item := range items { <li>{item.Title}</li> })` |
| `@js(...)` / `@js[T](...)` | Execute browser JS from Go logic with explicit `$var` injection. | `name := @js[string](window.prompt("Rename:", $current))` |
| `@style(...)` | Declare CSS rules directly inside a `.gox` file (module-level or component-level). | `@style( .card { padding: 16px; } )` |

Only variables prefixed with `$` inside `@js(...)` are serialized and forwarded to the client, preventing accidental leakage of server-side objects such as database handles or tokens.

---

## Diagnostic Codes

Vex and the LSP emit structured diagnostics across `.gox` and `_mod.gox` files:

| Code | Severity | Meaning |
| --- | --- | --- |
| `E000` | Error | `.gox` syntax or parse error. |
| `E001` | Error | Unknown `_mod.gox` alias or missing `.gox` module in `from "..." use ...`. |
| `E002` | Error | `_mod.gox` alias used inside a Go `import` statement. |
| `E003` | Error | `.css` file or relative path (`./`, `../`) used inside a Go `import` statement. |
| `E004` | Error | Invalid or missing `.css` file in `from "<alias>" use "<file>.css"`. |
| `E005` | Error | Invalid Go syntax in top-level Go declaration (`type`, `const`, `var`, `func`). |
| `E006` | Error | Virtual import alias (`"gox/*"`, `"govex/*"`) used inside a plain `.go` file instead of the full Go module path. |
| `E010` | Error | Reserved GoVex package alias in `_mod.gox` (e.g. `styles`, `runtime`, `server`). |
| `E011` | Error | Alias conflicts with a Go standard library package name in `_mod.gox`. |
| `E012` | Error | Alias name in `_mod.gox` is not lowercase. |
| `E013` | Error | Duplicate alias definition in `_mod.gox`. |
| `E020` | Error | Target path in `_mod.gox` does not exist on disk. |
| `E021` | Error | Absolute path or path escaping project root (`..`) in `_mod.gox`. |
| `W022` | Warning | Multiple aliases in `_mod.gox` point to the exact same path. |
| `E030` | Error | `mod <name>` declaration mismatches the `_mod.gox` directory alias or expected module. |
| `E031` | Error | Referenced component is not exported (`export component`) or not found. |
| `E032` | Error | Circular dependency detected across GoX modules. |
| `W033` | Warning | Top-level Go variable in a component body reads reactive state at mount only (suggests `derived`). |
| `W034` | Warning | `<img>` element is missing an `alt` attribute (`alt=""` is allowed for decorative images). |
| `W035` | Warning | `<button>` element is missing or has an invalid `type` attribute (`button`, `submit`, or `reset`). |
| `W036` | Warning | `<a>` or `<router.Link>` has an interactive `onClick` handler without a valid `href`/`to` destination, or vice versa. |
| `W037` | Warning | Non-hidden `<input>`, `<select>`, or `<textarea>` has no accessible name: no non-empty `aria-label`, `aria-labelledby`, or `title`, no enclosing `<label>`, and no `<label for="...">` that matches its `id`. Inputs of type `hidden`, `submit`, `reset`, `button`, `image`, or a dynamic `type={...}` are skipped. |
| `W038` | Warning | `<div>` or `<span>` has an `onClick` handler without an interactive `role` (not `presentation`/`none`) and a `tabindex`; prefer `<button type="button">`. |
