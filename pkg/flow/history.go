package flow

// history stores previous snapshots in an eviction ring and undone snapshots
// in a stack. It is accessed only under the owning cell's mutex.
type history[S any] struct {
	limit  int
	past   []S
	oldest int
	used   int
	future []S
}

func (h *history[S]) record(current S) {
	h.pushPast(cloneValue(current))
	clear(h.future)
	h.future = h.future[:0]
}

func (h *history[S]) canStep(redo bool) bool {
	if redo {
		return len(h.future) > 0
	}
	return h.used > 0
}

func (h *history[S]) step(current *S, redo bool) bool {
	if !h.canStep(redo) {
		return false
	}
	if redo {
		h.pushPast(cloneValue(*current))
		var zero S
		last := len(h.future) - 1
		*current, h.future[last] = h.future[last], zero
		h.future = h.future[:last]
	} else {
		h.future = append(h.future, cloneValue(*current))
		*current = h.popPast()
	}
	return true
}

func (h *history[S]) pushPast(value S) {
	if h.used < len(h.past) {
		h.past[(h.oldest+h.used)%len(h.past)] = value
		h.used++
	} else if h.used < h.limit {
		h.past = append(h.past, value)
		h.used++
	} else {
		h.past[h.oldest] = value
		h.oldest = (h.oldest + 1) % len(h.past)
	}
}

func (h *history[S]) popPast() S {
	var zero S
	h.used--
	index := (h.oldest + h.used) % len(h.past)
	value := h.past[index]
	h.past[index] = zero
	return value
}
