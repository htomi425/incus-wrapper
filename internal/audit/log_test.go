package audit

import (
	"bytes"
	"encoding/json"
	"os"
	"sync"
	"testing"
)

func TestAppend(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "audit.jsonl"
	for range 2 {
		f, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		l := New(f)
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if err := l.Write(Record{Actor: "sample\nactor"}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile("audit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(lines) != 40 {
		t.Fatal("missing or broken audit records")
	}
	for _, line := range lines {
		var fields map[string]any
		if json.Unmarshal(line, &fields) != nil || len(fields) != 15 {
			t.Fatal("invalid JSONL schema")
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if f, err := Open(path); err == nil {
		_ = f.Close()
		t.Fatal("accepted public audit file")
	}
}

type shortWriter struct{ calls int }

func (w *shortWriter) Write(p []byte) (int, error) { w.calls++; return len(p) / 2, nil }
func TestIncompleteRecord(t *testing.T) {
	w := &shortWriter{}
	l := New(w)
	if l.Write(Record{}) == nil {
		t.Fatal("short write accepted")
	}
	if l.Write(Record{}) == nil || w.calls != 1 {
		t.Fatal("logger continued after short write")
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("audit.jsonl", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := Open("audit.jsonl"); err == nil {
		_ = f.Close()
		t.Fatal("incomplete record accepted")
	}
}
