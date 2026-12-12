package flow

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

type cartState struct {
	Items []string
	Meta  map[string]int
	Total int
}

type cartActions struct {
	Add    func(item string, price int)
	Update func(index int, item string)
	Reset  func()
}

func TestSessionFlowIsolationAndDeepClone(t *testing.T) {
	initial := cartState{
		Items: []string{"seed"},
		Meta:  map[string]int{"tier": 1},
		Total: 10,
	}
	cartFlow := Define("cart", initial)

	// Mutating caller's initial backing structures afterward must not affect sessions
	initial.Items[0] = "tampered"
	initial.Meta["tier"] = 99

	ctx1 := goxrt.NewContext()
	ctx2 := goxrt.NewContext()

	var dirty1, dirty2 atomic.Int32
	ctx1.OnDirty = func() { dirty1.Add(1) }
	ctx2.OnDirty = func() { dirty2.Add(1) }

	h1 := cartFlow.Use(ctx1)
	h2 := cartFlow.Use(ctx2)

	if h1.Data.Items[0] != "seed" || h1.Data.Meta["tier"] != 1 {
		t.Fatalf("expected cloned initial state, got: %+v", h1.Data)
	}

	h1.Ctrl.Mutate(func(s *cartState) {
		s.Items = append(s.Items, "pen")
		s.Meta["tier"] = 2
		s.Total = 25
	})

	if h1.Data.Total != 25 || len(h1.Data.Items) != 2 {
		t.Fatalf("expected immediate handle sync on mutate, got: %+v", h1.Data)
	}
	if dirty1.Load() != 1 || dirty2.Load() != 0 {
		t.Fatalf("expected only ctx1 dirty (got d1=%d d2=%d)", dirty1.Load(), dirty2.Load())
	}

	// Sibling session must remain untouched
	h2.Sync()
	if h2.Data.Total != 10 || len(h2.Data.Items) != 1 || h2.Data.Meta["tier"] != 1 {
		t.Fatalf("expected isolated session state for ctx2, got: %+v", h2.Data)
	}

	// Second component handle in ctx1 sees ctx1's mutated state after Sync
	h1b := cartFlow.Use(ctx1)
	if h1b.Data.Total != 25 || len(h1b.Data.Items) != 2 {
		t.Fatalf("expected shared session vault inside same ctx1, got: %+v", h1b.Data)
	}

	// Reset restores deep-cloned initial state
	h1.Ctrl.Reset()
	if h1.Data.Total != 10 || len(h1.Data.Items) != 1 || h1.Data.Items[0] != "seed" {
		t.Fatalf("expected reset to clean initial state, got: %+v", h1.Data)
	}
}

func TestActionFlowCollisionFree(t *testing.T) {
	cartFlow := DefineWithActions("cart_actions", cartState{Items: []string{"alpha"}}, func(ctrl Controller[cartState]) cartActions {
		return cartActions{
			Add: func(item string, price int) {
				ctrl.Mutate(func(s *cartState) {
					s.Items = append(s.Items, item)
					s.Total += price
				})
			},
			Update: func(index int, item string) {
				ctrl.Mutate(func(s *cartState) {
					if index >= 0 && index < len(s.Items) {
						s.Items[index] = item
					}
				})
			},
			Reset: func() {
				ctrl.Set(cartState{Items: []string{"custom-reset"}, Total: 99})
			},
		}
	})

	ctx := goxrt.NewContext()
	h := cartFlow.Use(ctx)

	h.Actions.Add("beta", 15)
	h.Actions.Update(0, "alpha-updated")
	if h.Data.Total != 15 || h.Data.Items[0] != "alpha-updated" || h.Data.Items[1] != "beta" {
		t.Fatalf("unexpected ActionFlow state after custom Update: %+v", h.Data)
	}

	// Calling user's Actions.Reset vs engine's Ctrl.Reset remain distinct
	h.Actions.Reset()
	if h.Data.Total != 99 || h.Data.Items[0] != "custom-reset" {
		t.Fatalf("expected custom Actions.Reset behavior, got: %+v", h.Data)
	}
	h.Ctrl.Reset()
	if h.Data.Total != 0 || h.Data.Items[0] != "alpha" {
		t.Fatalf("expected built-in Ctrl.Reset behavior, got: %+v", h.Data)
	}
}

func TestSharedFlowFanOutUnsubscribeAndRace(t *testing.T) {
	shared := DefineShared("online_counter", 0)

	reqCtx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	reqCtx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	ctx1 := goxrt.NewContext()
	ctx1.ReqCtx = reqCtx1
	ctx2 := goxrt.NewContext()
	ctx2.ReqCtx = reqCtx2

	var d1, d2 atomic.Int32
	ctx1.OnDirty = func() { d1.Add(1) }
	ctx2.OnDirty = func() { d2.Add(1) }

	h1 := shared.Use(ctx1)
	h2 := shared.Use(ctx2)

	h1.Ctrl.Mutate(func(v *int) { *v += 5 })
	h2.Sync()
	if h2.Data != 5 {
		t.Fatalf("expected ctx2 to sync shared value 5, got %d", h2.Data)
	}
	if d1.Load() != 1 || d2.Load() != 1 {
		t.Fatalf("expected fan-out OnDirty to both sessions, got d1=%d d2=%d", d1.Load(), d2.Load())
	}

	// Unsubscribe via ReqCtx cancellation
	cancel2()
	shared.Unsubscribe(ctx2)
	beforeD2 := d2.Load()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h1.Ctrl.Mutate(func(v *int) { *v++ })
			_ = h1.Ctrl.Get()
		}()
	}
	wg.Wait()

	h1.Sync()
	if h1.Data != 21 {
		t.Fatalf("expected final shared counter 21, got %d", h1.Data)
	}
	if d2.Load() != beforeD2 {
		t.Fatalf("expected unsubscribed ctx2 not to receive dirty notifications")
	}
}

func TestDerivedFlowsAndChaining(t *testing.T) {
	cart := Define("cart", cartState{Items: []string{"a", "b"}, Total: 30})
	discount := DefineWithActions("discount", 5, func(ctrl Controller[int]) func(int) {
		return func(v int) { ctrl.Set(v) }
	})

	itemCount := Derived(cart, func(s cartState) int {
		return len(s.Items)
	})
	doubledCount := Derived(itemCount, func(n int) int {
		return n * 2
	})
	finalTotal := Derived2(cart, discount, func(c cartState, d int) int {
		return c.Total - d
	})

	ctx := goxrt.NewContext()
	ch := cart.Use(ctx)
	dh := discount.Use(ctx)
	countHandle := itemCount.Use(ctx)
	doubledHandle := doubledCount.Use(ctx)
	totalHandle := finalTotal.Use(ctx)

	if countHandle.Data != 2 || doubledHandle.Data != 4 || totalHandle.Data != 25 {
		t.Fatalf("unexpected initial derived values: count=%d doubled=%d total=%d",
			countHandle.Data, doubledHandle.Data, totalHandle.Data)
	}

	ch.Ctrl.Mutate(func(s *cartState) {
		s.Items = append(s.Items, "c")
		s.Total = 50
	})
	dh.Actions(10)

	countHandle.Sync()
	doubledHandle.Sync()
	totalHandle.Sync()

	if countHandle.Data != 3 || doubledHandle.Data != 6 || totalHandle.Data != 40 {
		t.Fatalf("unexpected synced derived values: count=%d doubled=%d total=%d",
			countHandle.Data, doubledHandle.Data, totalHandle.Data)
	}
}

func TestDerived3ReadsThreeSources(t *testing.T) {
	a := Define("a", 1)
	b := Define("b", 2)
	c := Define("c", 3)
	// Positional weights make swapped or misrouted arguments change the result.
	combined := Derived3(a, b, c, func(x, y, z int) int { return x*100 + y*10 + z })

	ctx := goxrt.NewContext()
	h := combined.Use(ctx)
	if h.Data != 123 {
		t.Fatalf("unexpected initial Derived3 value: %d", h.Data)
	}

	a.Use(ctx).Ctrl.Set(4)
	h.Sync()
	if h.Data != 423 {
		t.Fatalf("unexpected Derived3 value after updating first source: %d", h.Data)
	}

	b.Use(ctx).Ctrl.Set(20)
	h.Sync()
	if h.Data != 603 {
		t.Fatalf("unexpected Derived3 value after updating second source: %d", h.Data)
	}

	c.Use(ctx).Ctrl.Set(7)
	h.Sync()
	if h.Data != 607 {
		t.Fatalf("unexpected Derived3 value after updating third source: %d", h.Data)
	}
}

func BenchmarkDerived3Value(b *testing.B) {
	a := Define("a", 1)
	bb := Define("b", 2)
	c := Define("c", 3)
	sum := Derived3(a, bb, c, func(x, y, z int) int { return x + y + z })
	ctx := goxrt.NewContext()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = sum.Value(ctx)
	}
}

func TestFlowBatching(t *testing.T) {
	a := Define("a", 0)
	b := Define("b", 0)

	ctx := goxrt.NewContext()
	var dirtyCount atomic.Int32
	ctx.OnDirty = func() { dirtyCount.Add(1) }

	ha := a.Use(ctx)
	hb := b.Use(ctx)

	Batch(ctx, func() {
		ha.Ctrl.Set(1)
		hb.Ctrl.Set(2)
		ha.Ctrl.Batch(func() {
			ha.Ctrl.Set(3)
			hb.Ctrl.Set(4)
		})
		if dirtyCount.Load() != 0 {
			t.Fatalf("expected 0 OnDirty calls mid-batch, got %d", dirtyCount.Load())
		}
	})

	if dirtyCount.Load() != 1 {
		t.Fatalf("expected exactly 1 OnDirty flush after batch, got %d", dirtyCount.Load())
	}
	if ha.Data != 3 || hb.Data != 4 {
		t.Fatalf("unexpected batched values: a=%d b=%d", ha.Data, hb.Data)
	}
}

func TestHistoryIsOptInAndSessionIsolated(t *testing.T) {
	base := Define("editor", cartState{Items: []string{"original"}, Meta: map[string]int{"rev": 0}})
	enabled := base.WithHistory(2)
	ctx := goxrt.NewContext()
	var dirty int
	ctx.OnDirty = func() { dirty++ }

	plain := base.Use(ctx)
	disabled := enabled.WithHistory(0).Use(ctx)
	for _, h := range []*Handle[cartState]{plain, disabled} {
		h.Ctrl.Reset()
		if h.Ctrl.CanUndo() || h.Ctrl.Undo() || h.Ctrl.CanRedo() || h.Ctrl.Redo() {
			t.Fatal("history must be disabled by default and for zero capacity")
		}
	}

	editor := enabled.Use(ctx)
	sibling := enabled.Use(ctx)
	other := enabled.Use(goxrt.NewContext())
	next := cartState{Items: []string{"first"}, Meta: map[string]int{"rev": 1}}
	editor.Ctrl.Set(next)
	next.Items[0] = "outside"
	next.Meta["rev"] = 99
	editor.Ctrl.Mutate(func(s *cartState) {
		s.Items[0], s.Meta["rev"] = "second", 2
	})
	editor.Ctrl.Reset() // The oldest entry is evicted: the last two states are first and second.
	editor.Data.Items[0] = "not stored"
	editor.Data.Meta["rev"] = 99

	if !editor.Ctrl.CanUndo() || !editor.Ctrl.Undo() || editor.Data.Items[0] != "second" {
		t.Fatalf("undo must immediately refresh the invoking handle: %+v", editor.Data)
	}
	if !sibling.Ctrl.Undo() || sibling.Data.Items[0] != "first" || sibling.Data.Meta["rev"] != 1 {
		t.Fatalf("handles in one session must share history without aliasing snapshots: %+v", sibling.Data)
	}
	if editor.Ctrl.CanUndo() || editor.Ctrl.Undo() || other.Ctrl.CanUndo() || other.Ctrl.CanRedo() {
		t.Fatal("undo must stop at capacity and not cross session boundaries")
	}
	if editor.Ctrl.Get().Meta["rev"] != 1 || other.Ctrl.Get().Meta["rev"] != 0 {
		t.Fatal("states must remain isolated")
	}
	if !editor.Ctrl.Redo() || editor.Data.Meta["rev"] != 2 || !editor.Ctrl.Redo() ||
		editor.Data.Items[0] != "original" || editor.Data.Meta["rev"] != 0 || editor.Ctrl.Redo() {
		t.Fatalf("redo round trip failed: %+v", editor.Data)
	}
	if !editor.Ctrl.Undo() || !editor.Ctrl.CanRedo() {
		t.Fatal("undo should make the last state redoable")
	}
	editor.Ctrl.Mutate(nil)
	if !editor.Ctrl.CanRedo() {
		t.Fatal("a nil mutation must not discard redo")
	}
	editor.Ctrl.Set(next)
	if editor.Ctrl.CanRedo() || editor.Ctrl.Redo() || !editor.Ctrl.Undo() || editor.Data.Meta["rev"] != 2 {
		t.Fatal("a new write must discard the redo branch and remain undoable")
	}
	if dirty != 12 {
		t.Fatalf("successful writes or steps should mark dirty exactly once, got %d", dirty)
	}
}

func TestSharedActionHistoryFanOutAndConcurrentUse(t *testing.T) {
	build := func(c Controller[int]) func(int) {
		return c.Set
	}
	store := DefineSharedWithActions("shared", 0, build).WithHistory(1)
	a, b := goxrt.NewContext(), goxrt.NewContext()
	var dirtyA, dirtyB atomic.Int32
	a.OnDirty = func() { dirtyA.Add(1) }
	b.OnDirty = func() {
		// Dirty callbacks must run outside locks; a callback may read state.
		_ = store.readFor(b)
		dirtyB.Add(1)
	}
	ha, hb := store.Use(a), store.Use(b)
	ha.Actions(1)
	hb.Actions(2)
	if !ha.Ctrl.Undo() || ha.Data != 1 || ha.Ctrl.Undo() || !hb.Ctrl.Redo() || hb.Data != 2 {
		t.Fatal("shared action history should retain one snapshot and refresh the invoking handle")
	}
	ha.Sync()
	if ha.Data != 2 || dirtyA.Load() != 4 || dirtyB.Load() != 4 {
		t.Fatal("all successful shared writes and steps must fan out")
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ha.Actions(3)
			hb.Ctrl.Undo()
			ha.Ctrl.Redo()
			_ = hb.Ctrl.CanUndo()
			_ = ha.Ctrl.CanRedo()
		}()
	}
	wg.Wait()
	if dirtyA.Load() != dirtyB.Load() {
		t.Fatal("all subscribers should receive every shared update")
	}
}

func sameCart(a, b cartState) bool {
	if a.Total != b.Total || len(a.Items) != len(b.Items) || len(a.Meta) != len(b.Meta) {
		return false
	}
	for i := range a.Items {
		if a.Items[i] != b.Items[i] {
			return false
		}
	}
	for k, v := range a.Meta {
		if w, ok := b.Meta[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestWithEqualSkipsNoOpWrites(t *testing.T) {
	initial := cartState{Items: []string{"seed"}, Meta: map[string]int{"rev": 0}, Total: 10}
	ctx := goxrt.NewContext()
	var dirty int
	ctx.OnDirty = func() { dirty++ }

	// Without a comparator every write marks the context dirty, even if nothing changed.
	plain := Define("plain", initial).Use(ctx)
	plain.Ctrl.Set(initial)
	plain.Ctrl.Mutate(func(*cartState) {})
	plain.Ctrl.Reset()
	if dirty != 3 {
		t.Fatalf("default flows must keep notifying on every write, got %d", dirty)
	}

	dirty = 0
	base := Define("cart", initial).WithEqual(sameCart)
	for name, def := range map[string]*Flow[cartState]{
		"WithEqual":             base,
		"WithEqual.WithHistory": base.WithHistory(5),
		"WithHistory.WithEqual": Define("cart", initial).WithHistory(5).WithEqual(sameCart),
	} {
		dirty = 0
		h := def.Use(ctx)
		h.Ctrl.Set(cartState{Items: []string{"seed"}, Meta: map[string]int{"rev": 0}, Total: 10})
		h.Ctrl.Mutate(func(s *cartState) { s.Total = 10 })
		h.Ctrl.Mutate(func(s *cartState) {
			s.Items[0] = "seed"
			s.Meta["rev"] = 0
		})
		h.Ctrl.Reset()
		h.Ctrl.Batch(func() { h.Ctrl.Set(initial) })
		if dirty != 0 {
			t.Fatalf("%s: equal writes must not mark dirty, got %d", name, dirty)
		}
		if h.Ctrl.CanUndo() {
			t.Fatalf("%s: equal writes must not record history", name)
		}

		h.Ctrl.Mutate(func(s *cartState) { s.Items[0] = "changed" })
		if dirty != 1 || h.Data.Items[0] != "changed" {
			t.Fatalf("%s: a real mutation must mark dirty once and refresh Data: dirty=%d data=%+v", name, dirty, h.Data)
		}
		h.Ctrl.Set(cartState{Items: []string{"changed"}, Meta: map[string]int{"rev": 0}, Total: 11})
		h.Ctrl.Reset()
		if dirty != 3 || h.Data.Total != 10 || h.Data.Items[0] != "seed" {
			t.Fatalf("%s: unequal Set and Reset must mark dirty: dirty=%d data=%+v", name, dirty, h.Data)
		}
		if name != "WithEqual" && !h.Ctrl.CanUndo() {
			t.Fatalf("%s: chaining must keep history enabled", name)
		}
	}

	// Each derived definition starts from the original initial state: no live state is copied.
	if got := base.Use(goxrt.NewContext()).Data; !sameCart(got, initial) {
		t.Fatalf("WithEqual must not copy live state, got %+v", got)
	}
	// A nil comparator restores the default behaviour.
	dirty = 0
	h := base.WithEqual(nil).Use(ctx)
	h.Ctrl.Set(initial)
	if dirty != 1 {
		t.Fatalf("a nil comparator must keep notifying on every write, got %d", dirty)
	}
}

type refState struct {
	Items []string
	Meta  map[string]int
	Count *int
	note  []string
}

func TestWithEqualInPlaceMutateOfClonedStorageRenders(t *testing.T) {
	ctx := goxrt.NewContext()
	var dirty int
	ctx.OnDirty = func() { dirty++ }
	n := 1
	h := Define("refs", refState{
		Items: []string{"a"},
		Meta:  map[string]int{"k": 1},
		Count: &n,
		note:  []string{"x"},
	}).WithEqual(func(prev, next refState) bool { return reflect.DeepEqual(prev, next) }).Use(ctx)

	// Exported slice, map, and pointer fields are deep-copied before Mutate, so
	// in-place changes through them differ from the stored state and render.
	h.Ctrl.Mutate(func(s *refState) { s.Items[0] = "b" })
	h.Ctrl.Mutate(func(s *refState) { s.Meta["k"] = 2 })
	h.Ctrl.Mutate(func(s *refState) { *s.Count = 2 })
	if dirty != 3 || h.Data.Items[0] != "b" || h.Data.Meta["k"] != 2 || *h.Data.Count != 2 || n != 1 {
		t.Fatalf("in-place changes to exported fields must not be skipped: dirty=%d data=%+v", dirty, h.Data)
	}

	// Storage behind unexported fields is shared with the stored state, so the
	// documented workaround is to replace it rather than modify it in place.
	h.Ctrl.Mutate(func(s *refState) { s.note = []string{"y"} })
	if dirty != 4 || h.Ctrl.Get().note[0] != "y" {
		t.Fatalf("replacing unexported storage must render: dirty=%d", dirty)
	}
}

func TestSharedActionFlowWithEqualSkipsFanOut(t *testing.T) {
	var calls atomic.Int32
	store := DefineSharedWithActions("presence", 0, func(c Controller[int]) func(int) {
		return c.Set
	}).WithEqual(func(prev, next int) bool {
		calls.Add(1)
		return prev == next
	})
	if !store.IsShared() || store.Name() != "presence" {
		t.Fatal("WithEqual must keep the name and shared scope")
	}

	a, b := goxrt.NewContext(), goxrt.NewContext()
	var dirtyA, dirtyB atomic.Int32
	a.OnDirty = func() { dirtyA.Add(1) }
	b.OnDirty = func() { dirtyB.Add(1) }
	ha, hb := store.Use(a), store.Use(b)

	ha.Actions(0)
	hb.Ctrl.Mutate(func(v *int) { *v += 0 })
	if dirtyA.Load() != 0 || dirtyB.Load() != 0 || calls.Load() != 2 {
		t.Fatalf("no-op shared writes must skip fan-out: a=%d b=%d calls=%d", dirtyA.Load(), dirtyB.Load(), calls.Load())
	}
	ha.Actions(1)
	if dirtyA.Load() != 1 || dirtyB.Load() != 1 {
		t.Fatalf("a changed shared value must fan out to every subscriber: a=%d b=%d", dirtyA.Load(), dirtyB.Load())
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ha.Actions(1)
			hb.Ctrl.Mutate(func(v *int) { *v = 1 })
			if i%2 == 0 {
				hb.Actions(2)
				ha.Ctrl.Set(1)
			}
			_ = ha.Ctrl.Get()
		}(i)
	}
	wg.Wait()
	if dirtyA.Load() != dirtyB.Load() {
		t.Fatal("every shared change must reach all subscribers")
	}
	if got := dirtyA.Load(); got < 1 || got > 17 {
		t.Fatalf("only changing writes may fan out, got %d notifications", got)
	}
}

func benchmarkSharedSet(b *testing.B, store *Flow[int]) {
	h := store.Use(goxrt.NewContext())
	for i := 0; i < 8; i++ {
		ctx := goxrt.NewContext()
		ctx.OnDirty = func() {}
		store.Use(ctx)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.Ctrl.Set(1)
	}
}

func BenchmarkSharedSetSameValueDefault(b *testing.B) {
	benchmarkSharedSet(b, DefineShared("bench", 1))
}

func BenchmarkSharedSetSameValueWithEqual(b *testing.B) {
	benchmarkSharedSet(b, DefineShared("bench", 1).WithEqual(func(a, b int) bool { return a == b }))
}

func BenchmarkMutateNoOpWithEqual(b *testing.B) {
	initial := cartState{Items: []string{"a", "b"}, Meta: map[string]int{"rev": 1}, Total: 3}
	h := Define("bench", initial).WithEqual(sameCart).Use(goxrt.NewContext())
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		h.Ctrl.Mutate(func(s *cartState) { s.Total = 3 })
	}
}
