# Decentralized State Management (`pkg/flow`)

`govex/flow` provides decentralized, zero-`<Provider>`, collision-free reactive state for GoVex components and Go backend services.

Every bound flow handle cleanly separates **user data**, **built-in engine controls**, and **custom business actions** into dedicated namespaces:

- **`Data`**: Fresh read-only snapshot of your state struct (e.g. `cart.Data.Items`, `cart.Data.Total`). Automatically refreshed at the start of every component render.
- **`Ctrl`**: Built-in engine primitives (`Get()`, `Set(next)`, `Mutate(func(*S))`, `Reset()`, `Batch(func())`).
- **`Actions`**: Optional custom methods (`DefineWithActions` / `DefineSharedWithActions`) so domain names like `Update` or `Reset` never collide with built-in engine methods.

---

## 1. Defining Session-Isolated Flows (`flow.Define`)

By default, a flow is **session-isolated**: each connected browser tab has its own independent state vault stored on `*runtime.Context` (with deep cloning of `initial` slices, maps, pointers, and structs).

```go
package store

import "github.com/newoxanamerym/GoVex/pkg/flow"

type CartState struct {
    Items []string
    Total float64
}

var Cart = flow.Define("cart", CartState{})
```

Inside any `.gox` component, attach it with `flow <name> = <expr>`:

```go
mod ui

import "my-app/core/store"

export component CartBadge() {
    flow cart = store.Cart

    return (
        <div>
            <span>{len(cart.Data.Items)} item(s) - {cart.Data.Total}</span>
            <button type="button" onClick={() => cart.Ctrl.Reset()}>Clear</button>
        </div>
    )
}
```

Vex automatically compiles `flow cart = store.Cart` to `cart := store.Cart.Use(ctx)` and inserts `cart.Sync()` at the start of every `render` pass.

---

## 2. Custom Actions Without Collisions (`DefineWithActions`)

When you define an actions struct, your methods live under `cart.Actions` cleanly isolated from `cart.Ctrl`:

```go
type CartActions struct {
    Add    func(name string, price float64)
    Update func(index int, name string)
    Reset  func()
}

var Cart = flow.DefineWithActions("cart", CartState{}, func(ctrl flow.Controller[CartState]) CartActions {
    return CartActions{
        Add: func(name string, price float64) {
            ctrl.Mutate(func(s *CartState) {
                s.Items = append(s.Items, name)
                s.Total += price
            })
        },
        Update: func(index int, name string) {
            ctrl.Mutate(func(s *CartState) {
                if index >= 0 && index < len(s.Items) {
                    s.Items[index] = name
                }
            })
        },
        Reset: func() {
            ctrl.Reset()
        },
    }
})
```

```go
export component ProductCard(name string, price float64) {
    flow cart = store.Cart

    return (
        <div>
            <span>Total: {cart.Data.Total}</span>
            <button type="button" onClick={() => cart.Actions.Add(name, price)}>Add</button>
            <button type="button" onClick={() => cart.Actions.Update(0, name)}>Rename #1</button>
            <button type="button" onClick={() => cart.Actions.Reset()}>Reset</button>
        </div>
    )
}
```

---

## 3. Shared Real-Time Multi-Tab Flows (`DefineShared`)

Use `flow.DefineShared` (or `flow.DefineSharedWithActions`) when a flow should be shared in real time across all subscribed browser sessions (such as live chat, presence, or shared boards):

```go
var Activity = flow.DefineShared("activity", ActivityState{})
```

When any session updates `Activity`, `pkg/flow` marks every active subscribed session dirty so all open tabs re-render automatically. Subscriptions are cleaned up automatically when a tab WebSocket disconnects (`ctx.ReqCtx.Done()`).

---

### Optional Undo and Redo

Enable bounded history on a flow definition, before binding components:

```go
var Draft = flow.Define("draft", DraftState{}).WithHistory(20)
```

The same builder works on `DefineShared`, `DefineWithActions`, and
`DefineSharedWithActions`. It returns a fresh definition with the same initial
state and scope, not a copy of live state. By default, or with a nonpositive
limit, all four history methods return `false` and retain no snapshots.

Call `Ctrl.CanUndo()` or `Ctrl.CanRedo()` to check availability, and
`Ctrl.Undo()` or `Ctrl.Redo()` to move one step. A successful step returns
`true`, immediately refreshes the invoking handle's `Data`, and notifies
the same components as other writes. A session flow keeps independent
history per session; undoing a shared flow affects all subscribers.

Each `Set`, non-nil `Mutate`, or `Reset` records the state before that
write, unless an equality comparator skips it (see below). A new write
after undo discards the redo branch. `Batch` groups
renders, not history steps. Snapshots use normal flow cloning: use
acyclic state made of concrete values and exported fields, rather than
relying on cloning mutable references hidden behind interface values or
unexported fields.

### Skipping No-Op Writes (`WithEqual`)

By default, every `Set`, `Mutate`, and `Reset` marks the session dirty (and, for
a shared flow, every subscribed session), even when the state did not change.
Opt in to an equality check to skip those redundant renders and WebSocket patches:

```go
var Score = flow.DefineShared("score", 0).WithEqual(func(prev, next int) bool {
    return prev == next
})

var Cart = flow.DefineWithActions("cart", CartState{}, buildCartActions).
    WithEqual(func(prev, next CartState) bool {
        return prev.Total == next.Total && slices.Equal(prev.Items, next.Items)
    })
```

`WithEqual` works on all four constructors and can be chained with
`WithHistory` in either order. Like `WithHistory`, it returns a fresh definition
with the same initial state and scope, not a copy of live state; a `nil`
comparator restores the default behaviour.

When `eq(prev, next)` returns `true`, the write is skipped: the state is not
stored, no undo snapshot is recorded, and no session is marked dirty. For
`Mutate`, `prev` is the stored state and `next` is the copy your function
changed, so compare by value rather than by slice, map, or pointer identity.
The comparator runs while the flow's state is locked: it must not modify or
retain its arguments or access the flow.

`next` is only as independent of `prev` as normal flow cloning makes it, the
same limit that applies to undo snapshots: mutable references hidden behind
interface values or unexported fields are shared, not copied. If `Mutate`
changes such storage in place, `prev` changes too, the comparator sees equal
values, and the write is skipped without a render. With `WithEqual`, use
acyclic state made of concrete values and exported fields, or replace such
storage (for example, assign a new slice) instead of modifying it.

---

## 4. Derived Flows (`flow.Derived`, `flow.Derived2`, `flow.Derived3`, `derived flow`)

Compute read-only derived values from one (`flow.Derived`), two (`flow.Derived2`), or three (`flow.Derived3`) upstream flows (including chaining on another `DerivedFlow` or `ActionFlow`):

```go
var CartCount = flow.Derived(store.Cart, func(s CartState) int {
    return len(s.Items)
})

var Summary = flow.Derived3(store.Cart, store.Discount, store.Tax, func(c CartState, d int, t int) int {
    return c.Total - d + t
})
```

Bind a `DerivedFlow` directly in `.gox` with `derived flow`:

```go
export component NavCartSummary() {
    derived flow count = store.CartCount

    return <span>Items: {count}</span>
}
```

`count` receives the computed value directly and stays up to date automatically at the start of every render (before local `derived` expressions run).

---

## 5. Batching Multiple Updates (`flow.Batch` / `Ctrl.Batch`)

Group multiple state mutations into at most one WebSocket render patch:

```go
cart.Ctrl.Batch(func() {
    cart.Actions.Add("Item A", 10)
    cart.Actions.Add("Item B", 25)
})
```
