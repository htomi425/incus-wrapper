package audit

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilePages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := NewFile(f)
	for i := 0; i < PageSize+1; i++ {
		if err := writer.Write(Record{Actor: fmt.Sprint(i), Action: "test", HostID: "alpha"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"beta", "alpha"} {
		if err := writer.Write(Record{Actor: "large", Action: "test", HostID: host, Target: strings.Repeat("界", blockSize)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	f, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	l := NewFile(f)
	allowed := func(host string) bool { return host == "alpha" }
	first, err := l.Query(t.Context(), allowed, Filter{}, 1)
	if err != nil || first.Recent || !first.More || len(first.Records) != PageSize || first.Records[0].Actor != "large" || first.Records[1].Actor != "50" {
		t.Fatalf("unexpected first page: %v", err)
	}
	second, err := l.Query(t.Context(), allowed, Filter{}, 2)
	if err != nil || second.More || len(second.Records) != 2 || second.Records[1].Actor != "0" {
		t.Fatalf("unexpected second page: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.Query(ctx, allowed, Filter{}, 1); err == nil {
		t.Error("ignored cancellation")
	}
	if _, err := f.WriteString("not JSON\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Query(t.Context(), allowed, Filter{}, 1); err == nil {
		t.Error("silently skipped damaged log")
	}
}

func TestRecentTail(t *testing.T) {
	l := New(io.Discard)
	for i := 0; i <= maxRecent; i++ {
		if err := l.Write(Record{Action: "test", Actor: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := l.Query(t.Context(), func(string) bool { return false }, Filter{Actor: "0"}, 1)
	if err != nil || !page.Recent || len(page.Records) > 0 {
		t.Error("expected oldest event to expire")
	}
}

func TestConcurrentQuery(t *testing.T) {
	l := New(io.Discard)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			if err := l.Write(Record{Action: "auth.login"}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 10 {
		if _, err := l.Query(t.Context(), func(string) bool { return false }, Filter{}, 1); err != nil {
			t.Error(err)
		}
	}
	<-done
}
