package text

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestStorable(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want bool
	}{
		{"", true},
		{"main", true},
		{"feature/ünïcödé-✓", true},
		{"tab\tand\nnewline\x01", true}, // other control characters are text to a database
		{"\uFFFD", true},                // the replacement character itself is a character
		{"a\x00b", false},
		{"\x00", false},
		{"\xff\xfe", false},
		{"caf\xe9", false},            // Latin-1
		{"cut \xe2\x9c", false},       // a character cut short
		{"\xed\xa0\x80", false},       // a surrogate half, which UTF-8 does not encode
		{"\xc0\x80", false},           // an overlong NUL
		{"ok\xf4\x90\x80\x80", false}, // past the last code point
	} {
		if got := Storable(tc.s); got != tc.want {
			t.Errorf("Storable(%q) = %v, want %v", tc.s, got, tc.want)
		}
	}
}

func TestUnstorable(t *testing.T) {
	type inner struct {
		Name  string
		Lines []int
	}
	type row struct {
		ID      int64
		Branch  string
		Tags    []string
		Meta    inner
		Ptr     *inner
		Files   []*inner
		Labels  map[string]string
		Any     any
		Created time.Time
		private string
	}
	clean := row{
		Branch: "main", Tags: []string{"a", "b"}, Meta: inner{Name: "m"}, Ptr: &inner{Name: "p"},
		Files: []*inner{{Name: "f"}, nil}, Labels: map[string]string{"k": "v"}, Any: "any", Created: time.Now(),
	}
	if s, found := Unstorable(clean); found {
		t.Errorf("Unstorable(clean row) found %q", s)
	}
	if s, found := Unstorable(&clean); found {
		t.Errorf("Unstorable(pointer to a clean row) found %q", s)
	}
	for _, v := range []any{nil, "", "main", 7, []string(nil), (*row)(nil), map[string]any{"a": []any{"b", 1.5, nil}}} {
		if s, found := Unstorable(v); found {
			t.Errorf("Unstorable(%#v) found %q", v, s)
		}
	}

	const bad = "x\x00y"
	for name, set := range map[string]func(*row){
		"a field":                  func(r *row) { r.Branch = bad },
		"a slice element":          func(r *row) { r.Tags = []string{"ok", bad} },
		"a nested struct":          func(r *row) { r.Meta.Name = bad },
		"behind a pointer":         func(r *row) { r.Ptr = &inner{Name: bad} },
		"a slice of pointers":      func(r *row) { r.Files = []*inner{nil, {Name: bad}} },
		"a map value":              func(r *row) { r.Labels = map[string]string{"k": bad} },
		"a map key":                func(r *row) { r.Labels = map[string]string{bad: "v"} },
		"an interface":             func(r *row) { r.Any = bad },
		"a decoded body's insides": func(r *row) { r.Any = map[string]any{"list": []any{1.0, map[string]any{"k": bad}}} },
	} {
		r := clean
		set(&r)
		if s, found := Unstorable(&r); !found || s != bad {
			t.Errorf("%s: Unstorable = %q, %v; want %q", name, s, found, bad)
		}
	}

	// A field no decoder and no caller outside the package can set is not
	// looked at.
	r := clean
	r.private = bad
	if s, found := Unstorable(r); found {
		t.Errorf("an unexported field was read: %q", s)
	}
	// An embedded struct's exported fields are set like any other, by a
	// decoder too, even when the struct's own name is not exported.
	type embedding struct {
		inner
		ID int
	}
	if s, found := Unstorable(embedding{inner: inner{Name: bad}}); !found || s != bad {
		t.Errorf("a field of an embedded struct: Unstorable = %q, %v; want %q", s, found, bad)
	}
	if s, found := Unstorable("\xff"); !found || s != "\xff" {
		t.Errorf("Unstorable(a bare string) = %q, %v", s, found)
	}
}

func TestClean(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"Ada Lovelace", "Ada Lovelace"},
		{"fix: naïve café ✓", "fix: naïve café ✓"},
		{"caf\xe9", "caf\uFFFD"},
		{"a\x00b", "a\uFFFDb"},
		{"\xff\xfe\xfd", "\uFFFD"},                 // one for the run
		{"\x00\x00", "\uFFFD\uFFFD"},               // one for each NUL
		{"a\xff\x00\xffb", "a\uFFFD\uFFFD\uFFFDb"}, // and they do not merge across a NUL
		{"kept \uFFFD as it is", "kept \uFFFD as it is"},
	} {
		if got := Clean(tc.in); got != tc.want {
			t.Errorf("Clean(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Whatever the bytes: Clean leaves text alone, and makes text of the rest
// without dropping or reordering what was text in it.
func FuzzClean(f *testing.F) {
	for _, seed := range []string{"", "main", "caf\xe9", "a\x00b", "\xff\x00\xfe", "✓\xe2\x9c", "\xed\xa0\x80"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := Clean(s)
		if !Storable(got) {
			t.Fatalf("Clean(%q) = %q, which is not storable", s, got)
		}
		if Storable(s) != (got == s) {
			t.Fatalf("Clean(%q) = %q: changed text, or kept what is not", s, got)
		}
		// What was text is still there, in order: taking the replacement
		// characters out of both leaves the same string.
		strip := func(s string) string {
			var b strings.Builder
			for _, r := range s {
				if r != utf8.RuneError && r != 0 {
					b.WriteRune(r)
				}
			}
			return b.String()
		}
		if strip(got) != strip(s) {
			t.Fatalf("Clean(%q) = %q lost or moved text", s, got)
		}
	})
}
