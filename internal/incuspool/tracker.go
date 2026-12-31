package incuspool

import (
	"time"

	"github.com/lxc/incus/v7/shared/api"
)

// Removal signals a vanished operation without asserting success or failure.
type Removal struct {
	ID      string `json:"id"`
	Removed bool   `json:"removed"`
	Outcome string `json:"outcome"`
}

// Operations returns a copy of active and recently completed operations.
func (h *Hub) Operations() []Operation {
	h.mu.Lock()
	defer h.mu.Unlock()
	ops := make([]Operation, 0, len(h.ops))
	for _, op := range h.ops {
		ops = append(ops, op)
	}
	return ops
}

func (h *Hub) record(op api.Operation) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordLocked(op)
}

func (h *Hub) recordLocked(op api.Operation) {
	prev := h.ops[op.ID]
	if op.ID == "" || prev.StatusCode.IsFinal() || (!op.StatusCode.IsFinal() && op.UpdatedAt.Before(prev.UpdatedAt)) {
		return
	}
	state := Operation{op.ID, op.StatusCode, op.MayCancel && !op.StatusCode.IsFinal(), op.UpdatedAt}
	h.noteChangeLocked(op.ID)
	h.ops[op.ID] = state
	if state.StatusCode.IsFinal() {
		h.recent = append(h.recent, op.ID)
		if len(h.recent) > 100 {
			oldest := h.recent[0]
			for m := range h.pending {
				if m.evicted == nil {
					m.evicted = make(map[string]Operation)
				}
				m.evicted[oldest] = h.ops[oldest]
			}
			h.noteChangeLocked(oldest)
			delete(h.ops, oldest)
			h.recent = h.recent[1:]
		}
	}
	h.publishLocked(Event{Location: op.Location, Type: api.EventTypeOperation, Timestamp: time.Now(), Payload: state})
	if !h.online {
		h.fallbackLocked(op.ID)
	}
}

// One bounded long poll per unfinished operation. After reconnect, require a successful
// poll begun on the current connection or a terminal result before retiring the worker. The timeout fits the pool HTTP limit.
func (h *Hub) fallbackLocked(id string) {
	if h.ctx.Err() != nil || h.waiting[id] || h.ops[id].StatusCode.IsFinal() {
		return
	}
	h.waiting[id] = true
	h.workers.Go(func() { h.wait(id) })
}

func (h *Hub) wait(id string) {
	for h.ctx.Err() == nil {
		select {
		case <-h.ctx.Done():
			return
		case h.slots <- struct{}{}:
		}
		h.mu.Lock()
		generation := h.generation
		h.mu.Unlock()
		op, _, err := h.server.GetOperationWait(id, 5)
		<-h.slots
		h.mu.Lock()
		sameStream := generation == h.generation
		// A wait can only update a still-tracked operation. In particular, a
		// completion evicted during the request must never be recreated.
		_, tracked := h.ops[id]
		if tracked && err == nil && op.ID == id && (sameStream || op.StatusCode.IsFinal()) {
			h.recordLocked(*op)
		}
		if sameStream && api.StatusErrorCheck(err, 404) {
			h.removeOperationLocked(id)
		}
		current, ok := h.ops[id]
		done := !ok || current.StatusCode.IsFinal() || (sameStream && h.online && err == nil)
		if done {
			delete(h.waiting, id)
		}
		h.mu.Unlock()
		if done {
			return
		}
		select {
		case <-time.After(time.Second):
		case <-h.ctx.Done():
			return
		}
	}
}

func (h *Hub) removeOperationLocked(id string) {
	current, ok := h.ops[id]
	if !ok || current.StatusCode.IsFinal() {
		return
	}
	h.noteChangeLocked(id)
	delete(h.ops, id)
	h.publishLocked(Event{Type: api.EventTypeOperation, Timestamp: time.Now(), Payload: Removal{ID: id, Removed: true, Outcome: "unknown"}})
}

// Track changes independently of the bounded display history. Snapshot results
// cannot overwrite newer events, wait results, removals or evictions.
func (h *Hub) noteChangeLocked(id string) {
	if h.snapshotChanges != nil {
		h.snapshotChanges[id] = true
	}
}

func (h *Hub) refreshOperations() {
	h.mu.Lock()
	h.snapshotChanges = make(map[string]bool)
	missing := make(map[string]bool)
	for id, op := range h.ops {
		if !op.StatusCode.IsFinal() {
			missing[id] = true
		}
	}
	h.mu.Unlock()

	ops, err := h.server.GetOperations()
	h.mu.Lock()
	defer h.mu.Unlock()
	defer func() { h.snapshotChanges = nil }()
	if err != nil {
		return
	}
	for _, op := range ops {
		delete(missing, op.ID)
		if !h.snapshotChanges[op.ID] {
			h.recordLocked(op)
		}
	}
	for id := range missing {
		if _, ok := h.ops[id]; ok {
			h.fallbackLocked(id)
		}
	}
}
