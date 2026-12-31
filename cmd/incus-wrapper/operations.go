package main

import (
	"context"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/auth"
	"github.com/htomi425/incus-wrapper/internal/httpapi"
	"github.com/htomi425/incus-wrapper/internal/incuspool"
)

func (d *dashboard) cancel(w http.ResponseWriter, r *http.Request) {
	v := view{Host: r.PathValue("host"), User: auth.Current(r)}
	id := r.PathValue("id")
	rec := audit.From(r)
	rec.Action = "operation.cancel"
	rec.Risk = "high"
	rec.Target = v.Host + "/" + id
	h, ok := d.pool.Host(v.Host)
	if !ok || h.ReadOnly || !validName(id) {
		httpapi.Reject(w, 403, "cancel_denied")
		return
	}
	client, err := d.scope(r, &v)
	if err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	if !v.Writable {
		httpapi.Reject(w, 403, "cancel_denied")
		return
	}
	rec.Project = v.Project
	rec.OperationID = id
	// Incus operation IDs can be looked up globally. Prove membership first.
	ops, err := client.GetOperations()
	if err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	for _, op := range ops {
		if op.ID != id {
			continue
		}
		if !op.MayCancel || op.StatusCode.IsFinal() {
			httpapi.Reject(w, 409, "not_cancelable")
			return
		}
		hub, err := d.pool.ProjectHubContext(r.Context(), v.Host, v.Project)
		if err != nil {
			httpapi.WriteError(w, problem(err))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		if err := hub.WaitReady(ctx); err != nil {
			httpapi.WriteError(w, problem(err))
			return
		}
		if _, ok := d.access.Revalidate(r); !ok {
			httpapi.Reject(w, 401, "unauthenticated")
			return
		}
		intent := *rec
		intent.Result = "authorized"
		if d.logger.Write(intent) != nil {
			httpapi.Reject(w, 503, "audit_unavailable")
			return
		}
		if err := hub.Cancel(id); err != nil {
			httpapi.WriteError(w, problem(err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpapi.Reject(w, 404, "operation_not_found")
}

// Send invalidations only. The next authenticated read checks project visibility
// again and never exposes raw events, cached resources or operation metadata.
func (d *dashboard) events(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" || !websocket.IsWebSocketUpgrade(r) || !d.access.OriginOK(r) {
		httpapi.Reject(w, 400, "invalid_upgrade")
		return
	}
	v := view{User: auth.Current(r), Host: r.URL.Query().Get("host_id")}
	if _, err := d.scope(r, &v); err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	hub, err := d.pool.ProjectHubContext(r.Context(), v.Host, v.Project)
	if err != nil {
		httpapi.WriteError(w, problem(err))
		return
	}
	up := websocket.Upgrader{CheckOrigin: d.access.OriginOK, HandshakeTimeout: 5 * time.Second}
	c, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	feed, release := hub.Subscribe()
	defer release()
	done := make(chan struct{})
	c.SetReadLimit(512)
	pong := func(string) error { return c.SetReadDeadline(time.Now().Add(time.Minute)) }
	if pong("") != nil {
		return
	}
	c.SetPongHandler(pong)
	go func() { defer close(done); _, _, _ = c.ReadMessage() }()
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-done:
			return
		case <-tick.C:
			if _, ok := d.access.Revalidate(r); !ok {
				return
			}
			if _, err := d.scope(r, &v); err != nil {
				return
			}
			if c.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
				return
			}
		case event, ok := <-feed:
			if !ok {
				return
			}
			if event.Type == "logging" {
				continue
			}
			user, ok := d.access.Revalidate(r)
			if !ok || user.ID != v.User.ID || !user.AllowsHost(v.Host) {
				return
			}
			msg := incuspool.Event{Type: event.Type, HostID: v.Host, Timestamp: event.Timestamp, Payload: struct{}{}}
			if c.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil || c.WriteJSON(msg) != nil {
				return
			}
		}
	}
}
