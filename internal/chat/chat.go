// Package chat validates in-session chat messages. Persistence lives
// in the host store; this package only normalizes bodies and authors
// so empty, oversized, or hostile input never reaches the log.
package chat

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxBody is the largest accepted chat body after trim, in bytes.
	MaxBody = 4096
	// MaxAuthor caps a stored display name.
	MaxAuthor = 64
	// MaxHistory is the per-session cap. Oldest lines drop first.
	MaxHistory = 2000
	// MaxSnapshotBytes caps one catch-up payload so a relay guest join
	// cannot exceed the relay's 4 MiB frame limit after sealing.
	MaxSnapshotBytes = 1 << 20
)

var (
	ErrEmpty  = errors.New("chat message is empty")
	ErrTooBig = errors.New("chat message is too long")
	ErrUTF8   = errors.New("chat message is not valid UTF-8")
)

// NormalizeBody trims space, rejects empty or oversized text, and
// strips control bytes other than newline and tab.
func NormalizeBody(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", ErrUTF8
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ErrEmpty
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "", ErrEmpty
	}
	if len(out) > MaxBody {
		return "", ErrTooBig
	}
	return out, nil
}

// FitSnapshot keeps the newest messages whose encoded size stays within
// MaxSnapshotBytes. truncated is true when older lines were omitted.
func FitSnapshot[T any](msgs []T, size func(T) int) (kept []T, truncated bool) {
	if len(msgs) == 0 {
		return msgs, false
	}
	total := 0
	start := len(msgs)
	for i := len(msgs) - 1; i >= 0; i-- {
		n := size(msgs[i])
		if n < 1 {
			n = 1
		}
		if total+n > MaxSnapshotBytes && start < len(msgs) {
			break
		}
		total += n
		start = i
	}
	return msgs[start:], start > 0
}

// NormalizeAuthor returns a stored display name. Empty becomes "guest".
func NormalizeAuthor(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "guest"
	}
	if utf8.RuneCountInString(s) <= MaxAuthor {
		return s
	}
	return string([]rune(s)[:MaxAuthor])
}
