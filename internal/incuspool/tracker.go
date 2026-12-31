package incuspool

import (
	"time"

	"github.com/lxc/incus/v7/shared/api"
)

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
// poll or a terminal result before retiring the worker. The timeout fits the pool HTTP limit.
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
		op, _, err := h.server.GetOperationWait(id, 5)
		<-h.slots
		h.mu.Lock()
		if err == nil {
			h.recordLocked(*op)
		}
		if api.StatusErrorCheck(err, 404) && !h.ops[id].StatusCode.IsFinal() {
			delete(h.ops, id)
		}
		current, ok := h.ops[id]
		done := !ok || current.StatusCode.IsFinal() || (h.online && err == nil)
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
