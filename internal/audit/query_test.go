package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		if err := json.NewEncoder(f).Encode(Record{Timestamp: time.Now(), Actor: "large", Action: "test", HostID: host, Target: strings.Repeat("界", blockSize)}); err != nil {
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
	first, err := l.ReadPage(t.Context(), allowed, Filter{}, 1)
	if err != nil || first.Recent || !first.More || len(first.Records) != PageSize || first.Records[0].Actor != "large" || first.Records[1].Actor != "50" {
		t.Fatalf("unexpected first page: %v", err)
	}
	second, err := l.ReadPage(t.Context(), allowed, Filter{}, 2)
	if err != nil || second.More || len(second.Records) != 2 || second.Records[1].Actor != "0" {
		t.Fatalf("unexpected second page: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.ReadPage(ctx, allowed, Filter{}, 1); err == nil {
		t.Error("ignored cancellation")
	}
	if _, err := f.WriteString("not JSON\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReadPage(t.Context(), allowed, Filter{}, 1); err == nil {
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
	page, err := l.ReadPage(t.Context(), func(string) bool { return true }, Filter{Actor: "0"}, 1)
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
		if _, err := l.ReadPage(t.Context(), func(string) bool { return true }, Filter{}, 1); err != nil {
			t.Error(err)
		}
	}
	<-done
}

func TestOversizedEvents(t *testing.T) {
	f, err := Open(filepath.Join(t.TempDir(), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	// Legacy JSONL lines may exceed the stdout retention budget.
	large := strings.Repeat("x", maxRecentBytes+1)
	if err := json.NewEncoder(f).Encode(Record{Timestamp: time.Now(), Action: "test", HostID: "alpha", Target: large}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []*Logger{NewFile(f), New(io.Discard)} {
		if err := l.Write(Record{Action: "test", HostID: large, Target: large, Result: "denied"}); err != nil {
			t.Fatal(err)
		}
		page, err := l.ReadPage(t.Context(), func(string) bool { return true }, Filter{}, 1)
		if err != nil || len(page.Records) == 0 {
			t.Fatalf("oversized event unavailable: %v", err)
		}
		row := page.Records[0]
		if row.HostID != Omitted || row.Target != Omitted || row.Result != "denied" {
			t.Error("oversized fields not explicitly marked")
		}
		if !page.Recent && (len(page.Records) != 2 || page.Records[1].Target != large) {
			t.Error("legacy record unavailable")
		}
	}
}

func TestBlankOldestRecord(t *testing.T) {
	f, err := Open(filepath.Join(t.TempDir(), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	l := NewFile(f)
	if err := l.Write(Record{Action: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReadPage(t.Context(), func(string) bool { return true }, Filter{}, 1); err == nil {
		t.Fatal("blank oldest line ignored")
	}
}
