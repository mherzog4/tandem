package chat

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeBody(t *testing.T) {
	got, err := NormalizeBody("  hello  ")
	if err != nil || got != "hello" {
		t.Fatalf("trim: %q %v", got, err)
	}
	if _, err := NormalizeBody("   \n\t  "); err != ErrEmpty {
		t.Fatalf("empty: %v", err)
	}
	if _, err := NormalizeBody(strings.Repeat("a", MaxBody+1)); err != ErrTooBig {
		t.Fatalf("too big: %v", err)
	}
	got, err = NormalizeBody("ok\x00\x07still")
	if err != nil || got != "okstill" {
		t.Fatalf("controls: %q %v", got, err)
	}
	if _, err := NormalizeBody(string([]byte{0xff, 0xfe, 'x'})); err != ErrUTF8 {
		t.Fatalf("utf8: %v", err)
	}
}

func TestNormalizeAuthor(t *testing.T) {
	if NormalizeAuthor("  Pat  ") != "Pat" {
		t.Fatal("trim author")
	}
	if NormalizeAuthor("") != "guest" {
		t.Fatal("empty author")
	}
	long := strings.Repeat("n", MaxAuthor+8)
	if utf8.RuneCountInString(NormalizeAuthor(long)) != MaxAuthor {
		t.Fatal("author cap")
	}
}
