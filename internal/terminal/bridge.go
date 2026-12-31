package terminal

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

type control struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// The SDK owns the Incus data sockets. Only PTY bytes cross this adapter.
type stream struct {
	*io.PipeReader
	browser  *websocket.Conn
	ctx      context.Context
	resize   chan control
	activity chan struct{}
	done     chan string
}

func (p *stream) finish(reason string) {
	select {
	case p.done <- reason:
	default:
	}
}
func (p *stream) Write(data []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	err := p.browser.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err == nil {
		err = p.browser.WriteMessage(websocket.BinaryMessage, data)
	}
	if err != nil {
		p.finish("write_failed")
		return 0, err
	}
	return len(data), nil
}

const maxPendingInput = 1 << 20

// The browser reader is the only producer for these single-slot channels.
// Once it takes a pending value, the replacement send cannot block.
func queueInput(input chan []byte, data []byte) bool {
	select {
	case pending := <-input:
		if len(data) > maxPendingInput-len(pending) {
			return false
		}
		data = append(pending, data...)
	default:
	}
	input <- data
	return true
}

func (p *stream) queueResize(msg control) {
	select {
	case <-p.resize:
	default:
	}
	p.resize <- msg
}

func (p *stream) read(in *io.PipeWriter) {
	// Keep reading close frames even if the SDK stops consuming stdin.
	input := make(chan []byte, 1)
	go func() {
		defer func() { _ = in.Close() }()
		for {
			select {
			case <-p.ctx.Done():
				return
			case data := <-input:
				if _, err := in.Write(data); err != nil {
					p.finish("input_closed")
					return
				}
			}
		}
	}()
	p.browser.SetReadLimit(64 << 10)
	for {
		kind, data, err := p.browser.ReadMessage()
		if err != nil {
			p.finish("disconnected")
			return
		}
		if kind == websocket.BinaryMessage {
			if len(data) == 0 {
				continue
			}
			if !queueInput(input, data) {
				p.finish("input_overflow")
				return
			}
		} else {
			var msg control
			if json.Unmarshal(data, &msg) != nil {
				p.finish("invalid_control")
				return
			}
			if msg.Type == "close" {
				p.finish("closed")
				return
			}
			if msg.Type != "resize" || msg.Cols == 0 || msg.Rows == 0 {
				p.finish("invalid_control")
				return
			}
			p.queueResize(msg)
		}
		select {
		case p.activity <- struct{}{}:
		default:
		}
	}
}

// Both v7.8.0 CLI handlers (cmd/incus/{exec,console}.go) send
// InstanceExecControl with decimal string dimensions.
func (p *stream) control(conn *websocket.Conn, exec bool) {
	for {
		select {
		case <-p.ctx.Done():
			return
		case msg := <-p.resize:
			size := api.InstanceExecControl{Command: "window-resize", Args: map[string]string{"width": strconv.Itoa(int(msg.Cols)), "height": strconv.Itoa(int(msg.Rows))}}
			if conn.SetWriteDeadline(time.Now().Add(5*time.Second)) != nil || conn.WriteJSON(size) != nil {
				if exec {
					p.drainOutput()
				} else {
					p.finish("resize_failed")
				}
				return
			}
		}
	}
}

// Exec can close control before its final output. DataDone still ends the
// bridge normally. Bound the grace period if the data socket also stalls.
func (p *stream) drainOutput() {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-timer.C:
			p.finish("resize_failed")
			return
		case <-p.resize:
		}
	}
}

func (p *stream) open(server incus.InstanceServer, t ticket) (incus.Operation, error) {
	if t.kind == "console" {
		disconnect := make(chan bool)
		attached := make(chan bool, 1)
		handler := func(conn *websocket.Conn) {
			// ConsoleInstance starts control before dialing the data socket.
			if !<-attached {
				_ = conn.Close()
				return
			}
			go func() { _, _, _ = conn.ReadMessage(); p.finish("console_ended") }()
			p.control(conn, false)
			// Let the SDK send its detach frame after the last resize write.
			close(disconnect)
		}
		op, err := server.ConsoleInstance(t.name, api.InstanceConsolePost{Type: "console", Width: 80, Height: 24}, &incus.InstanceConsoleArgs{Terminal: p, Control: handler, ConsoleDisconnect: disconnect})
		attached <- err == nil
		return op, err
	}
	done := make(chan bool)
	req := api.InstanceExecPost{Command: []string{"/bin/sh"}, Interactive: true, WaitForWS: true, Environment: map[string]string{"TERM": "xterm-256color"}, Width: 80, Height: 24}
	op, err := server.ExecInstance(t.name, req, &incus.InstanceExecArgs{Stdin: p, Stdout: p, DataDone: done, Control: func(c *websocket.Conn) {
		defer func() { _ = c.Close() }()
		p.control(c, true)
	}})
	if err == nil {
		go func() {
			select {
			case <-done:
				p.finish("exec_ended")
			case <-p.ctx.Done():
			}
		}()
	}
	return op, err
}

func (s *Service) bridge(r *http.Request, t ticket, conn *websocket.Conn) string {
	ctx, cancel := context.WithCancel(r.Context())
	reader, writer := io.Pipe()
	p := &stream{PipeReader: reader, browser: conn, ctx: ctx, resize: make(chan control, 1), activity: make(chan struct{}, 1), done: make(chan string, 1)}
	connected := make(chan struct{})
	defer func() {
		cancel()
		_ = reader.Close()
		// Hold the slot through outstanding SDK setup, including failed handshakes.
		<-connected
	}()
	go p.read(writer)
	go func() { defer close(connected); s.connect(p, r, t) }()
	idle := time.NewTimer(s.limits.Idle)
	defer idle.Stop()
	check := time.NewTicker(s.recheck)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return "canceled"
		case result := <-p.done:
			return result
		case <-idle.C:
			return "idle_timeout"
		case <-p.activity:
			idle.Reset(s.limits.Idle)
		case <-check.C:
			if !s.allowed(r, t) {
				return "access_revoked"
			}
		}
	}
}

func (s *Service) connect(p *stream, r *http.Request, t ticket) {
	hub, err := s.pool.ProjectHubContext(p.ctx, t.host, t.project)
	if err != nil {
		p.finish("host_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(p.ctx, 6*time.Second)
	defer cancel()
	if hub.WaitReady(ctx) != nil {
		p.finish("events_unavailable")
		return
	}
	_, err = hub.Mutate(func(server incus.InstanceServer) (incus.Operation, error) {
		if p.ctx.Err() != nil || !s.allowed(r, t) {
			return nil, context.Canceled
		}
		if client, ok := server.(*incus.ProtocolIncus); ok {
			server = client.WithContext(p.ctx)
		}
		return p.open(server, t)
	})
	if err != nil {
		p.finish("upstream_failed")
	}
}
