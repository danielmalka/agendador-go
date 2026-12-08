package history

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MaxLogEntries is how many service log records are kept.
	MaxLogEntries = 1000
	// MaxLogEntryBytes caps the message and the attributes of one record, together.
	MaxLogEntryBytes = 12 * 1024
)

// LogEntry is one record of the service log.
type LogEntry struct {
	ID        string
	Time      time.Time // UTC
	Level     slog.Level
	Message   string
	Attrs     string // key=value pairs, written as in the text log
	Truncated bool
}

// LogPage is a page of the service log, newest first. Next is empty on the last page. Dropped reports
// that older records already left the history.
type LogPage struct {
	Items   []LogEntry
	Next    string
	Dropped bool
}

type storedEntry struct {
	seq uint64
	LogEntry
}

// Log keeps the latest records of the service log. It is safe for concurrent use.
type Log struct {
	cursors cursors

	mu   sync.Mutex
	last uint64
	ring [MaxLogEntries]storedEntry // record n sits at (n-1) % MaxLogEntries
}

// NewLog builds an empty Log.
func NewLog() *Log {
	return &Log{cursors: newCursors("l")}
}

// Handler returns a slog.Handler that keeps in l the records of level or above. Join it to the handler
// that writes the log with slog.NewMultiHandler.
func (l *Log) Handler(level slog.Leveler) slog.Handler {
	text := &bytes.Buffer{}
	return logHandler{log: l, text: text, attrs: slog.NewTextHandler(text, &slog.HandlerOptions{Level: level})}
}

// logHandler lets a slog.TextHandler format the attributes, so they read as in the written log.
type logHandler struct {
	log   *Log
	text  *bytes.Buffer // written by attrs, guarded by log.mu
	attrs slog.Handler
}

// blankPrefix is what the text handler writes before the attributes of a record with no time and no message.
const blankPrefix = `level=INFO msg=""`

func (h logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.attrs.Enabled(ctx, level)
}

func (h logHandler) WithAttrs(aa []slog.Attr) slog.Handler {
	h.attrs = h.attrs.WithAttrs(aa)
	return h
}

func (h logHandler) WithGroup(name string) slog.Handler {
	h.attrs = h.attrs.WithGroup(name)
	return h
}

func (h logHandler) Handle(ctx context.Context, r slog.Record) error {
	blank := slog.NewRecord(time.Time{}, slog.LevelInfo, "", 0)
	r.Attrs(func(a slog.Attr) bool {
		blank.AddAttrs(a)
		return true
	})

	h.log.mu.Lock()
	defer h.log.mu.Unlock()
	h.text.Reset()
	if err := h.attrs.Handle(ctx, blank); err != nil {
		return err
	}
	attrs := strings.TrimSpace(strings.TrimPrefix(h.text.String(), blankPrefix))
	h.log.add(r.Time, r.Level, r.Message, attrs)
	return nil
}

// add stores one record; the caller holds l.mu.
func (l *Log) add(at time.Time, level slog.Level, message, attrs string) {
	message, cutMessage := clip(message, MaxLogEntryBytes)
	attrs, cutAttrs := clip(attrs, MaxLogEntryBytes-len(message))
	l.last++
	l.ring[(l.last-1)%MaxLogEntries] = storedEntry{seq: l.last, LogEntry: LogEntry{
		ID:        "l" + strconv.FormatUint(l.last, 10),
		Time:      at.UTC(),
		Level:     level,
		Message:   message,
		Attrs:     strings.Clone(attrs),
		Truncated: cutMessage || cutAttrs,
	}}
}

// Entries lists the service log, newest first. limit zero means DefaultPageSize; before is a LogPage.Next.
func (l *Log) Entries(_ context.Context, limit int, before string) (LogPage, error) {
	all, last := l.snapshot()
	items, next, err := page(l.cursors, all, func(e storedEntry) uint64 { return e.seq }, last, limit, before)
	if err != nil {
		return LogPage{}, err
	}
	out := LogPage{Items: make([]LogEntry, len(items)), Next: next, Dropped: last > MaxLogEntries}
	for i, e := range items {
		out.Items[i] = e.LogEntry
	}
	return out, nil
}

// snapshot copies the kept records, newest first.
func (l *Log) snapshot() ([]storedEntry, uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := min(l.last, MaxLogEntries)
	all := make([]storedEntry, 0, kept)
	for seq := l.last; seq > l.last-kept; seq-- {
		all = append(all, l.ring[(seq-1)%MaxLogEntries])
	}
	return all, l.last
}
