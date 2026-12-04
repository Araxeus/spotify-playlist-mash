package spotify

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateDescriptionKeepsValidUTF8(t *testing.T) {
	long := strings.Repeat("שיר • ", 80)
	got := TruncateDescription(long)
	if !utf8.ValidString(got) {
		t.Fatal("truncated description is not valid UTF-8")
	}
	if n := utf8.RuneCountInString(got); n != 300 {
		t.Fatalf("got %d runes, want 300", n)
	}
	if short := TruncateDescription("a\nb"); short != "a b" {
		t.Fatalf("newlines not flattened: %q", short)
	}
}
