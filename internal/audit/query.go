package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"time"
)

const (
	PageSize       = 50
	MaxPage        = 1000000
	maxRecent      = 500
	maxRecentBytes = 8 << 20
	blockSize      = 64 << 10
)

type Filter struct {
	Host, Actor, Action, Risk, Result string
	From, Until                       time.Time
}

func (f Filter) matches(r Record) bool {
	return (f.Host == "" || r.HostID == f.Host) &&
		(f.Actor == "" || r.Actor == f.Actor) &&
		(f.Action == "" || r.Action == f.Action) &&
		(f.Risk == "" || r.Risk == f.Risk) &&
		(f.Result == "" || r.Result == f.Result) &&
		!r.Timestamp.Before(f.From) && (f.Until.IsZero() || r.Timestamp.Before(f.Until))
}

type Page struct {
	Records []Record `json:"records"`
	Number  int      `json:"page"`
	More    bool     `json:"has_more"`
	Recent  bool     `json:"recent_only"`
}

// Called under the writer lock. Retain only complete, immutable JSON lines
// when the destination (normally stdout) cannot be queried.
func (l *Logger) remember(line []byte) {
	l.recent = append(l.recent, line)
	l.recentBytes += len(line)
	for len(l.recent) > maxRecent || l.recentBytes > maxRecentBytes {
		l.recentBytes -= len(l.recent[0])
		l.recent[0] = nil
		l.recent = l.recent[1:]
	}
}

// Snapshot only the end offset or slice headers while holding the lock.
// Reading through ReadAt neither blocks appends nor moves the writer offset.
func (l *Logger) snapshot() (io.ReaderAt, int64, error) {
	l.mu.Lock()
	if l.failed != nil {
		err := l.failed
		l.mu.Unlock()
		return nil, 0, err
	}
	if l.file == nil {
		lines := slices.Clone(l.recent)
		size := l.recentBytes
		l.mu.Unlock()
		return bytes.NewReader(bytes.Join(lines, nil)), int64(size), nil
	}
	defer l.mu.Unlock()
	info, err := l.file.Stat()
	if err != nil {
		return nil, 0, err
	}
	return l.file, info.Size(), nil
}

func (l *Logger) ReadPage(ctx context.Context, allowsHost func(string) bool, f Filter, number int) (Page, error) {
	page := Page{Records: []Record{}, Number: number, Recent: l.file == nil}
	if number < 1 || number > MaxPage {
		return page, errors.New("invalid page")
	}
	src, end, err := l.snapshot()
	if err != nil {
		return page, err
	}
	skip := (number - 1) * PageSize
	err = reverseLines(ctx, src, end, func(line []byte) (bool, error) {
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			return false, err
		}
		if r.Timestamp.IsZero() || r.Action == "" {
			return false, errors.New("invalid audit record")
		}
		if !allowsHost(r.HostID) || !f.matches(r) {
			return false, nil
		}
		if skip > 0 {
			skip--
			return false, nil
		}
		if len(page.Records) == PageSize {
			page.More = true
			return true, nil
		}
		page.Records = append(page.Records, r)
		return false, nil
	})
	return page, err
}

// Feed the scanner backwards so a query can stop after one page even on
// large files. Restore byte order only after the scanner has framed a line.
type backwards struct {
	src io.ReaderAt
	end int64
}

func (b *backwards) Read(p []byte) (int, error) {
	if b.end == 0 {
		return 0, io.EOF
	}
	size := min(b.end, int64(len(p)))
	b.end -= size
	n, err := b.src.ReadAt(p[:size], b.end)
	slices.Reverse(p[:n])
	return n, err
}

func reverseLines(ctx context.Context, src io.ReaderAt, end int64, visit func([]byte) (bool, error)) error {
	if end == 0 {
		return nil
	}
	var last [1]byte
	if _, err := src.ReadAt(last[:], end-1); err != nil {
		return err
	}
	if last[0] != '\n' || end == 1 {
		return errors.New("invalid audit line")
	}
	// Move the final delimiter to the end of the reversed stream. This
	// preserves even a blank oldest line as a token for JSON validation.
	scanner := bufio.NewScanner(io.MultiReader(&backwards{src, end - 1}, bytes.NewReader([]byte{'\n'})))
	// Older private logs predate the writer's field limits. Allow any line
	// within this snapshot, growing the buffer only as needed.
	scanner.Buffer(make([]byte, blockSize), int(min(end, int64(math.MaxInt))))
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scanner.Bytes()
		slices.Reverse(line)
		stop, err := visit(line)
		if err != nil || stop {
			return err
		}
	}
	return scanner.Err()
}
