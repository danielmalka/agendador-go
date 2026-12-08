// Package history keeps in memory what the scheduler did: its runs and its own log. Both are bounded,
// and a restart starts them empty.
package history

import (
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// DefaultPageSize is used when a query asks for no particular number of items.
	DefaultPageSize = 50
	// MaxPageSize caps a page.
	MaxPageSize = 100
)

var (
	// ErrRunNotFound indicates a run that never existed or already left the history.
	ErrRunNotFound = errors.New("run_not_found")
	// ErrInvalidCursor indicates a cursor this list never issued.
	ErrInvalidCursor = errors.New("invalid_cursor")
	// ErrCursorExpired indicates a cursor whose item left the history: start again from the first page.
	ErrCursorExpired = errors.New("cursor_expired")
)

// cursors issues and reads the cursors of one list. The session part is new in every process, so a
// cursor from before a restart is expired instead of pointing at an unrelated item.
type cursors struct {
	list    string
	session string
}

func newCursors(list string) cursors {
	return cursors{list: list, session: rand.Text()}
}

func (c cursors) encode(seq uint64) string {
	return c.list + "." + c.session + "." + strconv.FormatUint(seq, 10)
}

// decode returns the sequence number in cursor. last is the highest number the list has given out.
func (c cursors) decode(cursor string, last uint64) (uint64, error) {
	parts := strings.Split(cursor, ".")
	if len(parts) != 3 || parts[0] != c.list || len(parts[1]) != len(c.session) {
		return 0, ErrInvalidCursor
	}
	seq, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil || seq == 0 {
		return 0, ErrInvalidCursor
	}
	if parts[1] != c.session {
		return 0, ErrCursorExpired
	}
	if seq > last {
		return 0, fmt.Errorf("%w: %d was never issued", ErrInvalidCursor, seq)
	}
	return seq, nil
}

// page cuts one page out of items, which are ordered newest first. before is exclusive; next is
// empty when nothing older is left.
func page[T any](c cursors, items []T, seqOf func(T) uint64, last uint64, limit int, before string) (out []T, next string, err error) {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	limit = min(limit, MaxPageSize)
	if before != "" {
		seq, err := c.decode(before, last)
		if err != nil {
			return nil, "", err
		}
		i := slices.IndexFunc(items, func(item T) bool { return seqOf(item) == seq })
		if i < 0 {
			return nil, "", ErrCursorExpired
		}
		items = items[i+1:]
	}
	if len(items) <= limit {
		return items, "", nil
	}
	return items[:limit], c.encode(seqOf(items[limit-1])), nil
}

// clip makes s valid UTF-8 and at most limit bytes long without splitting a rune. cut reports that
// text was left out.
func clip(s string, limit int) (clipped string, cut bool) {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	if len(s) <= limit {
		return s, false
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n]), true // Clone: do not keep the longer text alive
}
