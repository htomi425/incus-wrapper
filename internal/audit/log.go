// Package audit emits append-only JSONL. The schema is an allowlist: arbitrary
// request bodies, headers, credentials, Incus metadata and error text are never
// serialized. Only server-defined error codes go in Error.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/htomi425/incus-wrapper/internal/httpapi"
)

type Record struct {
	Timestamp   time.Time `json:"ts"`
	RequestID   string    `json:"request_id"`
	Actor       string    `json:"actor"`
	Role        string    `json:"role"`
	ClientIP    string    `json:"client_ip"`
	HostID      string    `json:"host_id"`
	Project     string    `json:"project"`
	Action      string    `json:"action"`
	Target      string    `json:"target"`
	Risk        string    `json:"risk"`
	Confirmed   bool      `json:"confirmation_verified"`
	OperationID string    `json:"operation_id"`
	Status      int       `json:"status_code"`
	Result      string    `json:"result"`
	Error       string    `json:"error"`
}

type Logger struct {
	mu  sync.Mutex
	out io.Writer
}

func New(out io.Writer) *Logger { return &Logger{out: out} }

func Open(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, errors.New("cannot open audit log")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode()&^0600 != 0 {
		_ = f.Close()
		return nil, errors.New("audit log must be a private regular file")
	}
	return f, nil
}

func (l *Logger) Write(record Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	record.Timestamp = time.Now().UTC()
	return json.NewEncoder(l.out).Encode(record)
}

type key struct{}

func From(r *http.Request) *Record {
	rec, _ := r.Context().Value(key{}).(*Record)
	return rec
}

type response struct {
	http.ResponseWriter
	status int
}

func (w *response) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

// Wrap surrounds authentication so denied attempts are recorded too. GET and
// WebSocket upgrades retain the original ResponseWriter.
func (l *Logger) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "POST", "PUT", "PATCH", "DELETE":
		default:
			next.ServeHTTP(w, r)
			return
		}
		rec := &Record{RequestID: httpapi.RequestID(w), Action: "request", Risk: "low"}
		switch r.URL.Path {
		case "/api/v1/auth/login":
			rec.Action = "auth.login"
		case "/api/v1/auth/logout":
			rec.Action = "auth.logout"
		}
		out := &response{ResponseWriter: w}
		defer func() {
			rec.Status = out.status
			switch {
			case out.status == 0:
				rec.Status = 500
				rec.Result = "error"
			case out.status == 202:
				rec.Result = "accepted"
			case out.status < 300:
				rec.Result = "success"
			case out.status < 500:
				rec.Result = "denied"
			default:
				rec.Result = "error"
			}
			if rec.Status >= 400 && rec.Error == "" {
				rec.Error = http.StatusText(rec.Status)
			}
			if err := l.Write(*rec); err != nil {
				log.Print("audit result write failed")
			}
		}()
		next.ServeHTTP(out, r.WithContext(context.WithValue(r.Context(), key{}, rec)))
	})
}
