// Package text says which strings the store can hold. A string that came
// with a request is whatever bytes its sender chose, and Postgres takes
// only some of them as text: valid UTF-8 with no NUL byte, whether the
// value is to be kept in a row or only compared against one. Any other
// fails the statement. So each place that turns a request's bytes into
// strings — the URL, a form, a JSON body, a report's file paths — asks
// here first, and answers for what it finds as the malformed request it is.
package text

import (
	"reflect"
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
