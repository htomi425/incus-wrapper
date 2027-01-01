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
	mu          sync.Mutex
	out         io.Writer
	failed      error
	file        *os.File
	recent      [][]byte
	recentBytes int
}

func New(out io.Writer) *Logger { return &Logger{out: out} }

// NewFile enables queries against the private descriptor returned by Open.
func NewFile(f *os.File) *Logger { return &Logger{out: f, file: f} }

func Open(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, errors.New("cannot open audit log")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode()&^0600 != 0 {
		_ = f.Close()
		return nil, errors.New("audit log must be a private regular file")
	}
	if info.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err != nil || last[0] != '\n' {
			_ = f.Close()
			return nil, errors.New("audit log has an incomplete final line")
		}
	}
	return f, nil
}

const (
	maxFieldBytes = 16 << 10
	Omitted       = "[oversized value omitted]"
)

// Several fields originate in request paths. Limit them before JSON escaping
// can expand the same input multiple times across host, project and target.
// Replace the entire value so a partial ID cannot be mistaken for another ID.
func (r *Record) boundFields() {
	for _, field := range []*string{
		&r.RequestID, &r.Actor, &r.Role, &r.ClientIP, &r.HostID, &r.Project, &r.Action,
		&r.Target, &r.Risk, &r.OperationID, &r.Result, &r.Error,
	} {
		if len(*field) > maxFieldBytes {
			*field = Omitted
		}
	}
}

func (l *Logger) Write(record Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	// A partial record must never absorb a subsequent authorization.
	if l.failed != nil {
		return l.failed
	}
	record.Timestamp = time.Now().UTC()
	record.boundFields()
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	n, err := l.out.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil && l.file == nil {
		l.remember(data)
	}
	l.failed = err
	return err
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

func (w *response) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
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
