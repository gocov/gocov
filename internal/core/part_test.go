package core

import (
	"strings"
	"testing"
)

// One logical part keys one bucket whoever sends it, a blank part is the
// default, and a name that cannot be a storage key is refused.
func TestNormalizePart(t *testing.T) {
	for raw, want := range map[string]string{
		"":             DefaultPart,
		"   ":          DefaultPart,
		"backend":      "backend",
		" Backend ":    "backend",
		"e2e.chrome_1": "e2e.chrome_1",
	} {
		if got, err := NormalizePart(raw); err != nil || got != want {
			t.Errorf("NormalizePart(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"-lead", ".hidden", "has space", "a/b", strings.Repeat("a", 65)} {
		if got, err := NormalizePart(raw); err == nil {
			t.Errorf("NormalizePart(%q) = %q, want an error", raw, got)
		}
	}
}

// A part is the sender's, a megabyte of it: the refusal says how the name
// starts, and is no longer for it.
func TestNormalizePartRefusalDoesNotGrowWithThePart(t *testing.T) {
	_, err := NormalizePart(strings.Repeat("A", 1<<20))
	want := `invalid part "` + strings.Repeat("a", 64) + `"…: want up to 64 alphanumeric`
	if err == nil || !strings.HasPrefix(err.Error(), want) || len(err.Error()) > 256 {
		t.Errorf("err = %.200v, want one of at most 256 bytes starting %s", err, want)
	}
	if _, err := NormalizePart("has space"); err == nil || !strings.HasPrefix(err.Error(), `invalid part "has space": want`) {
		t.Errorf("err = %v, want the part quoted whole", err)
	}
}
