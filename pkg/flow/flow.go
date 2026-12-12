package flow

import (
	"reflect"
	"sync"

	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

// Controller exposes built-in mutation and batching primitives (`Ctrl` namespace)
// separated from user state fields (`Data`) and custom business actions (`Actions`).
type Controller[S any] struct {
	get     func() S
	set     func(S)
	mutate  func(func(*S))
	reset   func()
	batch   func(func())
	step    func(redo bool) bool
	canStep func(redo bool) bool
}

// Get returns a fresh snapshot of the current flow state.
func (c Controller[S]) Get() S {
	return c.get()
}

// Set replaces the current flow state with next and notifies subscribed components.
func (c Controller[S]) Set(next S) {
	c.set(next)
}

// Mutate applies an in-place update fn to a writable pointer and notifies subscribers.
func (c Controller[S]) Mutate(fn func(*S)) {
	c.mutate(fn)
}

// Reset restores the flow state to a fresh clone of its initial value.
func (c Controller[S]) Reset() {
	c.reset()
}

// Batch executes fn while coalescing multiple mutations on the bound context into a single render patch.
func (c Controller[S]) Batch(fn func()) {
	c.batch(fn)
}

// Undo restores the previous snapshot, or returns false if none is available.
func (c Controller[S]) Undo() bool { return c.step != nil && c.step(false) }

// Redo restores the next snapshot, or returns false if none is available.
func (c Controller[S]) Redo() bool { return c.step != nil && c.step(true) }

// CanUndo reports whether the flow has a previous snapshot.
func (c Controller[S]) CanUndo() bool { return c.canStep != nil && c.canStep(false) }

// CanRedo reports whether the flow has a next snapshot.
func (c Controller[S]) CanRedo() bool { return c.canStep != nil && c.canStep(true) }

// Handle binds a Flow to a component context with separated Data (read) and Ctrl (write) namespaces.
type Handle[S any] struct {
	Data S
	Ctrl Controller[S]
	mu   sync.Mutex
	sync func() S
}

// Sync refreshes Data from the underlying vault or shared store.
// Vex inserts Sync() automatically at the beginning of every component render.
func (h *Handle[S]) Sync() {
	if h != nil && h.sync != nil {
		next := h.sync()
		h.mu.Lock()
		h.Data = next
		h.mu.Unlock()
	}
}

// ActionHandle binds an ActionFlow to a component context with separated Data, Ctrl, and Actions namespaces.
type ActionHandle[S, A any] struct {
	Data    S
	Ctrl    Controller[S]
	Actions A
	mu      sync.Mutex
	sync    func() S
}

// Sync refreshes Data from the underlying vault or shared store.
// Vex inserts Sync() automatically at the beginning of every component render.
func (h *ActionHandle[S, A]) Sync() {
	if h != nil && h.sync != nil {
		next := h.sync()
		h.mu.Lock()
		h.Data = next
		h.mu.Unlock()
	}
}

// DerivedHandle binds a read-only DerivedFlow to a component context.
type DerivedHandle[R any] struct {
	Data R
	mu   sync.Mutex
	sync func() R
}

// Sync recomputes Data from the upstream flow(s).
// Vex inserts Sync() automatically at the beginning of every component render.
func (h *DerivedHandle[R]) Sync() {
	if h != nil && h.sync != nil {
		next := h.sync()
		h.mu.Lock()
		h.Data = next
		h.mu.Unlock()
	}
}

// Readable is implemented by Flow, ActionFlow, and DerivedFlow so any flow can feed Derived/Derived2/Derived3.
type Readable[S any] interface {
	readFor(ctx *goxrt.Context) S
}

type cell[S any] struct {
	mu      sync.RWMutex
	val     S
	history *history[S]
}

// Flow represents a decentralized, session-isolated (or opt-in shared) reactive state container.
type Flow[S any] struct {
	name       string
	initial    S
	maxHistory int
	equal      func(prev, next S) bool
	shared     *cell[S]

	mu   sync.RWMutex
	subs map[*goxrt.Context]struct{}
}

// Define declares a session-isolated flow backed by each session's Context vault.
func Define[S any](name string, initial S) *Flow[S] {
	return newFlow(name, initial, false, 0, nil)
}

// DefineShared declares a shared multi-session flow whose updates fan out in real time across subscribers.
func DefineShared[S any](name string, initial S) *Flow[S] {
	return newFlow(name, initial, true, 0, nil)
}

// WithHistory returns a new flow definition with the same name, initial state,
// session scope, and equality comparator. It does not copy live state or subscribers.
// A nonpositive maxSteps disables history.
func (f *Flow[S]) WithHistory(maxSteps int) *Flow[S] {
	return newFlow(f.name, f.initial, f.IsShared(), maxSteps, f.equal)
}

// WithEqual returns a new flow definition with the same name, initial state,
// session scope, and history limit that skips writes for which eq(prev, next)
// returns true: Set, Mutate, and Reset then store nothing, record no history,
// and mark no session dirty (no shared fan-out). It does not copy live state
// or subscribers. A nil eq restores the default of notifying on every write.
//
// eq runs while the flow's state is locked, so it must not modify or retain
// its arguments or access the flow. For Mutate, prev is the stored state and
// next is the mutated copy, so eq should compare by value, not by slice, map,
// or pointer identity.
//
// next is only as independent of prev as normal flow cloning makes it:
// mutable references hidden behind interface values or unexported fields are
// shared, not copied. Changing such storage in place changes prev as well, so
// eq sees equal values and the write is skipped without a render. Keep mutable
// data in exported fields of concrete type, or replace such storage instead of
// modifying it.
func (f *Flow[S]) WithEqual(eq func(prev, next S) bool) *Flow[S] {
	return newFlow(f.name, f.initial, f.IsShared(), f.maxHistory, eq)
}

func newFlow[S any](name string, initial S, shared bool, maxSteps int, eq func(prev, next S) bool) *Flow[S] {
	f := &Flow[S]{name: name, initial: cloneValue(initial), maxHistory: maxSteps, equal: eq}
	if shared {
		f.shared = f.newCell()
		f.subs = make(map[*goxrt.Context]struct{})
	}
	return f
}

func (f *Flow[S]) newCell() *cell[S] {
	c := &cell[S]{val: cloneValue(f.initial)}
	if f.maxHistory > 0 {
		c.history = &history[S]{limit: f.maxHistory}
	}
	return c
}

// Name returns the flow identifier.
func (f *Flow[S]) Name() string { return f.name }

// IsShared reports whether this flow shares state across all subscribed sessions.
func (f *Flow[S]) IsShared() bool { return f.shared != nil }

func (f *Flow[S]) readFor(ctx *goxrt.Context) S {
	f.subscribe(ctx)
	c := f.cellFor(ctx)
	c.mu.RLock()
	defer c.mu.RUnlock()
	return cloneValue(c.val)
}

func (f *Flow[S]) cellFor(ctx *goxrt.Context) *cell[S] {
	if f.shared != nil {
		return f.shared
	}
	if ctx == nil {
		return f.newCell()
	}
	raw := ctx.VaultGetOrCreate(f, func() any { return f.newCell() })
	return raw.(*cell[S])
}

func (f *Flow[S]) subscribe(ctx *goxrt.Context) {
	if !f.IsShared() || ctx == nil {
		return
	}
	f.mu.Lock()
	if f.subs == nil {
		f.subs = make(map[*goxrt.Context]struct{})
	}
	_, already := f.subs[ctx]
	if !already {
		f.subs[ctx] = struct{}{}
	}
	f.mu.Unlock()

	if !already && ctx.ReqCtx != nil {
		go func() {
			<-ctx.ReqCtx.Done()
			f.Unsubscribe(ctx)
		}()
	}
}

// Unsubscribe removes ctx from a shared flow's notification set.
func (f *Flow[S]) Unsubscribe(ctx *goxrt.Context) {
	if !f.IsShared() || ctx == nil {
		return
	}
	f.mu.Lock()
	delete(f.subs, ctx)
	f.mu.Unlock()
}

func (f *Flow[S]) notifyShared() {
	f.mu.RLock()
	targets := make([]*goxrt.Context, 0, len(f.subs))
	for sub := range f.subs {
		targets = append(targets, sub)
	}
	f.mu.RUnlock()

	for _, sub := range targets {
		sub.MarkDirty()
	}
}

func (f *Flow[S]) notify(ctx *goxrt.Context) {
	if f.IsShared() {
		f.notifyShared()
	} else if ctx != nil {
		ctx.MarkDirty()
	}
}

func (f *Flow[S]) setFor(ctx *goxrt.Context, next S) {
	f.write(ctx, func(S) S { return cloneValue(next) })
}

func (f *Flow[S]) mutateFor(ctx *goxrt.Context, fn func(*S)) {
	if fn == nil {
		return
	}
	f.write(ctx, func(old S) S {
		next := cloneValue(old)
		fn(&next)
		return next
	})
}

func (f *Flow[S]) write(ctx *goxrt.Context, next func(S) S) {
	if f.cellFor(ctx).write(next, f.equal) {
		f.notify(ctx)
	}
}

// write stores next(current) and reports whether it did; it stores nothing
// when equal reports the new value equal to the current one.
func (c *cell[S]) write(next func(S) S, equal func(prev, next S) bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	value := next(c.val)
	if equal != nil && equal(c.val, value) {
		return false
	}
	if c.history != nil {
		c.history.record(c.val)
	}
	c.val = value
	return true
}

func (f *Flow[S]) stepFor(ctx *goxrt.Context, redo bool) bool {
	if !f.cellFor(ctx).step(redo) {
		return false
	}
	f.notify(ctx)
	return true
}

func (c *cell[S]) step(redo bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.history != nil && c.history.step(&c.val, redo)
}

func (f *Flow[S]) canStepFor(ctx *goxrt.Context, redo bool) bool {
	c := f.cellFor(ctx)
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.history != nil && c.history.canStep(redo)
}

func (f *Flow[S]) boundController(ctx *goxrt.Context, read func() S, afterWrite func()) Controller[S] {
	return Controller[S]{
		get: read,
		set: func(next S) {
			f.setFor(ctx, next)
			afterWrite()
		},
		mutate: func(fn func(*S)) {
			f.mutateFor(ctx, fn)
			afterWrite()
		},
		reset: func() {
			f.setFor(ctx, f.initial)
			afterWrite()
		},
		batch: func(fn func()) {
			Batch(ctx, fn)
			afterWrite()
		},
		step: func(redo bool) bool {
			if !f.stepFor(ctx, redo) {
				return false
			}
			afterWrite()
			return true
		},
		canStep: func(redo bool) bool { return f.canStepFor(ctx, redo) },
	}
}

// Use attaches the flow to ctx (subscribing if shared) and returns a handle with separated Data and Ctrl.
func (f *Flow[S]) Use(ctx *goxrt.Context) *Handle[S] {
	read := func() S { return f.readFor(ctx) }
	h := &Handle[S]{
		Data: read(),
		sync: read,
	}
	h.Ctrl = f.boundController(ctx, read, h.Sync)
	return h
}

// ActionFlow binds custom Actions onto an underlying Flow so user action names never collide with Ctrl methods.
type ActionFlow[S, A any] struct {
	core  *Flow[S]
	build func(Controller[S]) A
}

// DefineWithActions declares a session-isolated flow with a custom Actions namespace built from its Controller.
func DefineWithActions[S, A any](name string, initial S, build func(ctrl Controller[S]) A) *ActionFlow[S, A] {
	return &ActionFlow[S, A]{
		core:  Define(name, initial),
		build: build,
	}
}

// DefineSharedWithActions declares a shared multi-session flow with a custom Actions namespace.
func DefineSharedWithActions[S, A any](name string, initial S, build func(ctrl Controller[S]) A) *ActionFlow[S, A] {
	return &ActionFlow[S, A]{
		core:  DefineShared(name, initial),
		build: build,
	}
}

// WithHistory returns a new action flow definition with bounded undo/redo.
// See Flow.WithHistory for the lifetime and capacity rules.
func (af *ActionFlow[S, A]) WithHistory(maxSteps int) *ActionFlow[S, A] {
	return &ActionFlow[S, A]{core: af.core.WithHistory(maxSteps), build: af.build}
}

// WithEqual returns a new action flow definition that skips no-op writes.
// See Flow.WithEqual for the comparison and lifetime rules.
func (af *ActionFlow[S, A]) WithEqual(eq func(prev, next S) bool) *ActionFlow[S, A] {
	return &ActionFlow[S, A]{core: af.core.WithEqual(eq), build: af.build}
}

// Name returns the flow identifier.
func (af *ActionFlow[S, A]) Name() string { return af.core.Name() }

// IsShared reports whether this flow shares state across all subscribed sessions.
func (af *ActionFlow[S, A]) IsShared() bool { return af.core.IsShared() }

// Unsubscribe removes ctx from a shared ActionFlow's notification set.
func (af *ActionFlow[S, A]) Unsubscribe(ctx *goxrt.Context) {
	af.core.Unsubscribe(ctx)
}

func (af *ActionFlow[S, A]) readFor(ctx *goxrt.Context) S {
	return af.core.readFor(ctx)
}

// Use attaches the ActionFlow to ctx and returns a handle with Data, Ctrl, and Actions.
func (af *ActionFlow[S, A]) Use(ctx *goxrt.Context) *ActionHandle[S, A] {
	read := func() S { return af.core.readFor(ctx) }
	h := &ActionHandle[S, A]{
		Data: read(),
		sync: read,
	}
	h.Ctrl = af.core.boundController(ctx, read, h.Sync)
	if af.build != nil {
		h.Actions = af.build(h.Ctrl)
	}
	return h
}

// DerivedFlow is a read-only computed flow derived from one, two, or three upstream Readable flows.
type DerivedFlow[R any] struct {
	compute func(ctx *goxrt.Context) R
}

// Derived creates a read-only flow computed from source (for use with `derived flow name = ...` in .gox).
func Derived[S, R any](source Readable[S], compute func(S) R) *DerivedFlow[R] {
	return &DerivedFlow[R]{
		compute: func(ctx *goxrt.Context) R {
			return compute(source.readFor(ctx))
		},
	}
}

// Derived2 creates a read-only flow computed from two upstream Readable flows.
func Derived2[S1, S2, R any](s1 Readable[S1], s2 Readable[S2], compute func(S1, S2) R) *DerivedFlow[R] {
	return &DerivedFlow[R]{
		compute: func(ctx *goxrt.Context) R {
			return compute(s1.readFor(ctx), s2.readFor(ctx))
		},
	}
}

// Derived3 creates a read-only flow computed from three upstream Readable flows.
func Derived3[S1, S2, S3, R any](s1 Readable[S1], s2 Readable[S2], s3 Readable[S3], compute func(S1, S2, S3) R) *DerivedFlow[R] {
	return &DerivedFlow[R]{
		compute: func(ctx *goxrt.Context) R {
			return compute(s1.readFor(ctx), s2.readFor(ctx), s3.readFor(ctx))
		},
	}
}

func (d *DerivedFlow[R]) readFor(ctx *goxrt.Context) R {
	return d.compute(ctx)
}

// Value computes the derived result for ctx.
func (d *DerivedFlow[R]) Value(ctx *goxrt.Context) R {
	return d.compute(ctx)
}

// Use binds the derived flow to ctx and returns a read-only DerivedHandle.
func (d *DerivedFlow[R]) Use(ctx *goxrt.Context) *DerivedHandle[R] {
	read := func() R { return d.compute(ctx) }
	return &DerivedHandle[R]{
		Data: read(),
		sync: read,
	}
}

// Batch executes fn while batching all MarkDirty notifications on ctx into at most one patch.
func Batch(ctx *goxrt.Context, fn func()) {
	ctx.Batch(fn)
}

func cloneValue[S any](v S) S {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return v
	}
	cloned := cloneReflect(rv)
	return cloned.Interface().(S)
}

func cloneReflect(rv reflect.Value) reflect.Value {
	switch rv.Kind() {
	case reflect.Slice:
		if rv.IsNil() {
			return rv
		}
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out.Index(i).Set(cloneReflect(rv.Index(i)))
		}
		return out

	case reflect.Map:
		if rv.IsNil() {
			return rv
		}
		out := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), cloneReflect(iter.Value()))
		}
		return out

	case reflect.Array:
		out := reflect.New(rv.Type()).Elem()
		for i := 0; i < rv.Len(); i++ {
			out.Index(i).Set(cloneReflect(rv.Index(i)))
		}
		return out

	case reflect.Ptr:
		if rv.IsNil() {
			return rv
		}
		out := reflect.New(rv.Type().Elem())
		out.Elem().Set(cloneReflect(rv.Elem()))
		return out

	case reflect.Struct:
		out := reflect.New(rv.Type()).Elem()
		out.Set(rv)
		for i := 0; i < rv.NumField(); i++ {
			f := out.Field(i)
			if f.CanSet() {
				f.Set(cloneReflect(rv.Field(i)))
			}
		}
		return out

	default:
		return rv
	}
}
