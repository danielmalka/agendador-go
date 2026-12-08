package history

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func entries(t *testing.T, l *Log, limit int, before string) LogPage {
	t.Helper()
	p, err := l.Entries(context.Background(), limit, before)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLogKeepsRecordsFromTheLevelUp(t *testing.T) {
	l := NewLog()
	logger := slog.New(l.Handler(slog.LevelWarn))
	logger.Debug("no")
	logger.Info("no")
	logger.Warn("job skipped", "job", "a b", "exit_code", 3)
	logger.With("bound", 1).WithGroup("g").Error("job failed", "msg", "x", "level", "y")
	logger.Error("bare")

	p := entries(t, l, 0, "")
	if len(p.Items) != 3 || p.Next != "" || p.Dropped {
		t.Fatalf("page = %+v", p)
	}
	bare, grouped, skipped := p.Items[0], p.Items[1], p.Items[2]
	if skipped.Message != "job skipped" || skipped.Level != slog.LevelWarn || skipped.Attrs != `job="a b" exit_code=3` ||
		skipped.ID != "l1" || skipped.Time.Location() != time.UTC || skipped.Time.IsZero() || skipped.Truncated {
		t.Fatalf("skipped = %+v", skipped)
	}
	if grouped.Attrs != "bound=1 g.msg=x g.level=y" || grouped.Message != "job failed" {
		t.Fatalf("grouped = %+v", grouped)
	}
	if bare.Attrs != "" || bare.ID != "l3" {
		t.Fatalf("bare = %+v", bare)
	}
}

func TestLogEntryIsBounded(t *testing.T) {
	for name, c := range map[string]struct {
		message, value string
		cut            bool
	}{
		"fits exactly":     {message: strings.Repeat("m", MaxLogEntryBytes)},
		"message over":     {message: strings.Repeat("m", MaxLogEntryBytes+1), cut: true},
		"attributes over":  {message: "m", value: strings.Repeat("é", MaxLogEntryBytes), cut: true},
		"invalid in input": {message: "bad \xff"},
	} {
		l := NewLog()
		args := []any{}
		if c.value != "" {
			args = append(args, "v", c.value)
		}
		slog.New(l.Handler(slog.LevelInfo)).Info(c.message, args...)
		e := entries(t, l, 0, "").Items[0]
		if size := len(e.Message) + len(e.Attrs); size > MaxLogEntryBytes || !utf8.ValidString(e.Message+e.Attrs) || e.Truncated != c.cut {
			t.Errorf("%s: %d bytes, truncated %v", name, size, e.Truncated)
		}
	}
}

func TestLogRingPagesAndExpiry(t *testing.T) {
	ctx := context.Background()
	l := NewLog()
	logger := slog.New(l.Handler(slog.LevelInfo))
	for i := 1; i <= MaxLogEntries; i++ {
		logger.Info(fmt.Sprint("m", i))
	}
	first := entries(t, l, 2, "")
	if first.Dropped || first.Items[0].Message != "m1000" || first.Items[1].Message != "m999" {
		t.Fatalf("page = %+v", first)
	}

	logger.Info("m1001")
	second := entries(t, l, 2, first.Next)
	if !second.Dropped || second.Items[0].Message != "m998" {
		t.Fatalf("a new record must not shift an older page: %+v", second)
	}

	count, next := 0, ""
	var last string
	for {
		p := entries(t, l, 100, next)
		count += len(p.Items)
		last = p.Items[len(p.Items)-1].Message
		if next = p.Next; next == "" {
			break
		}
	}
	if count != MaxLogEntries || last != "m2" {
		t.Fatalf("walked %d down to %s", count, last)
	}

	for i := range MaxLogEntries {
		logger.Info(fmt.Sprint("later", i))
	}
	if _, err := l.Entries(ctx, 2, first.Next); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("expired: %v", err)
	}
	if _, err := NewLog().Entries(ctx, 2, first.Next); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("after a restart: %v", err)
	}
	if _, err := l.Entries(ctx, 2, NewStore().cursors.encode(1)); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("runs cursor: %v", err)
	}
	if p := entries(t, NewLog(), 0, ""); len(p.Items) != 0 || p.Next != "" || p.Dropped {
		t.Fatalf("empty = %+v", p)
	}
}

func TestConcurrentLogging(t *testing.T) {
	l := NewLog()
	logger := slog.New(l.Handler(slog.LevelInfo))
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			own := logger.With("worker", w)
			for i := range 200 {
				own.Info(fmt.Sprint("w", w), "i", i)
				if _, err := l.Entries(context.Background(), 5, ""); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	for _, e := range entries(t, l, 100, "").Items {
		if worker := strings.TrimPrefix(e.Message, "w"); !strings.HasPrefix(e.Attrs, "worker="+worker+" i=") {
			t.Fatalf("attributes of another record: %q %q", e.Message, e.Attrs)
		}
	}
}
