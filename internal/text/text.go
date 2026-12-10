// Package text says which strings the store can hold. A string that came
// with a request is whatever bytes its sender chose, and Postgres takes
// only some of them as text: valid UTF-8 with no NUL byte, whether the
// value is to be kept in a row or only compared against one. Any other
// fails the statement. So each place that turns a request's bytes into
// strings — the URL, a form, a JSON body, a report's file paths — asks
// here first, and answers for what it finds as the malformed request it is.
//
// The package also says how much of such a string is said back. A string
// is as long as its sender chose too — a megabyte of file path, of element
// name, of form field — and the error that refuses it is sent in the
// answer and written to the log. So whatever repeats a request's text
// repeats it through Quote, Excerpt or DecodeError, which keep a message
// from growing with what it repeats.
package text

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Storable reports whether s is text a database column holds: valid UTF-8
// with no NUL byte. The empty string is.
func Storable(s string) bool {
	return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

// Unstorable returns the first string in v that is not Storable, and
// whether there is one. It looks through pointers, interfaces, slices,
// arrays, maps (keys and values) and the exported fields of structs, so v
// can be a string, a decoded request body or a row on its way to the
// store. It does not expect a value that points back at itself.
func Unstorable(v any) (string, bool) {
	return unstorable(reflect.ValueOf(v))
}

func unstorable(v reflect.Value) (string, bool) {
	switch v.Kind() {
	case reflect.String:
		if s := v.String(); !Storable(s) {
			return s, true
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			return unstorable(v.Elem())
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if s, found := unstorable(v.Index(i)); found {
				return s, true
			}
		}
	case reflect.Map:
		for iter := v.MapRange(); iter.Next(); {
			if s, found := unstorable(iter.Key()); found {
				return s, true
			}
			if s, found := unstorable(iter.Value()); found {
				return s, true
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			// Only what a decoder or a caller can set: a time.Time's
			// insides, say, are not text anyone sent. An embedded struct
			// is looked into whatever its name, for its exported fields.
			if f := v.Type().Field(i); !f.IsExported() && !f.Anonymous {
				continue
			}
			if s, found := unstorable(v.Field(i)); found {
				return s, true
			}
		}
	}
	return "", false
}

// replacement is U+FFFD, the character Unicode keeps for "something here
// was not text".
const replacement = "\uFFFD"

// Clean returns s as text a database column holds, with U+FFFD standing
// in for each NUL byte and each run of bytes that is not UTF-8. It is for
// text that is only ever shown — a commit subject, an author, a file's
// name — where refusing the whole request over one byte would be worse
// than showing where the byte was. Text that names something is refused
// instead (Storable): a cleaned name would be another name.
func Clean(s string) string {
	if Storable(s) {
		return s
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, replacement), "\x00", replacement)
}

// MaxWhole is the longest text, in bytes, that Quote, Excerpt and
// DecodeError repeat whole. It is as long as the longest names there are —
// a file path a report may have (profile.MaxPathLen, which the profile
// package holds to it) and a branch (store.MaxBranchLen) — so that
// whatever can be a name is named in full.
const MaxWhole = 1024

// excerptLen is how many characters are repeated of text longer than
// MaxWhole: enough to find it by, in a report or a request.
const excerptLen = 64

// Quote is how an error repeats text of the request it refuses: a path, a
// line, a field, a number that is none. The text is quoted as %q quotes
// it, so the error holds no NUL byte and nothing that is not UTF-8 for it,
// and is whole while it is no longer than MaxWhole. Of longer text there
// is only the start, and an ellipsis after the closing quote.
func Quote(s string) string {
	if len(s) <= MaxWhole {
		return strconv.Quote(s)
	}
	return fmt.Sprintf("%.*q…", excerptLen, s)
}

// Excerpt is Quote without the quotes, for text that is repeated as it is
// — a decoder's message, a value the message's format quotes itself: s
// while it is no longer than MaxWhole, and otherwise its start and an
// ellipsis. What it returns is never longer than MaxWhole.
func Excerpt(s string) string {
	if len(s) <= MaxWhole {
		return s
	}
	return fmt.Sprintf("%.*s…", excerptLen, s)
}

// DecodeError is the error for input a decoder could not read — an XML or
// JSON document, a multipart form: the decoder's own, after what was being
// read. A decoder repeats its input too — the name of an element it did
// not expect, an attribute that is no number, a line that is no header —
// so its message is held to the lengths Quote keeps. Only to those: it is
// the decoder's wording and is not quoted, so what it repeats is there as
// the input had it. A message cut short stands in for the error it came
// from, which is then no longer wrapped.
func DecodeError(what string, err error) error {
	if msg := err.Error(); len(msg) > MaxWhole {
		return fmt.Errorf("%s: %s", what, Excerpt(msg))
	}
	return fmt.Errorf("%s: %w", what, err)
}
