// Package junit reads JUnit XML test reports into a flat list of test
// cases with their durations and outcomes. Nearly every test runner writes
// the format, directly or through a reporter: Go through gotestsum or
// go-junit-report, Jest through jest-junit, pytest, JUnit and Gradle,
// PHPUnit, xcodebuild through xcpretty.
//
// The package only reads. What is kept of a case, and how many cases an
// upload may carry, is the pipeline's to decide (core.AcceptTests).
package junit

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gocov/gocov/internal/text"
)

// Outcome is how a test case ended.
type Outcome string

const (
	Passed  Outcome = "passed"
	Failed  Outcome = "failed" // a <failure> or an <error>
	Skipped Outcome = "skipped"
)

// Case is one <testcase> of a report.
type Case struct {
	// Suite is the case's classname — the package, module or class the
	// runner grouped it under — or, when it has none, the name of the
	// nearest enclosing <testsuite> that has one.
	Suite    string
	Name     string
	Duration time.Duration
	Outcome  Outcome
	// Message is a failed case's failure message: the message attribute of
	// its first <failure> or <error>, or that element's text when the
	// attribute is missing. Empty for cases that did not fail. At most
	// maxMessageBytes of the text are read.
	Message string
}

var (
	// ErrNotJUnit means the document's root element is neither
	// <testsuites> nor <testsuite>.
	ErrNotJUnit = errors.New("not a JUnit XML report: the root element must be <testsuites> or <testsuite>")
	// ErrTooManyCases means the report holds more test cases than the
	// caller allowed; reading stops there rather than holding them all.
	ErrTooManyCases = errors.New("too many test cases")
)

const (
	// maxDepth bounds element nesting. Real reports nest suites a few
	// levels deep; the bound keeps a hostile document from growing the
	// suite stack without limit.
	maxDepth = 64
	// maxDuration clamps a case's time, so one garbled attribute cannot
	// produce a duration nothing downstream can add or display.
	maxDuration = 24 * time.Hour
	// maxMessageBytes is how much of a failure's text is collected when it
	// carries no message attribute: the text is usually a stack trace, and
	// only its start is worth keeping.
	maxMessageBytes = 4 << 10
)

// Parse reads one JUnit XML report. Both root shapes are accepted — a
// <testsuites> wrapping suites, or a bare <testsuite> — and suites may
// nest. It fails with ErrTooManyCases as soon as the report holds more
// than maxCases test cases.
//
// Reports in the wild carry characters XML forbids: ANSI colour codes in
// failure output, written raw or as character references. Those are read
// as spaces, invalid UTF-8 as U+FFFD, and HTML entities such as &nbsp; are
// understood, so a report is refused only when it is not well-formed XML.
//
// A report is whatever its sender chose, megabytes of it, and the error
// that refuses one is sent back and logged: it repeats the report only as
// text.DecodeError and text.Quote do, and so does not grow with it.
func Parse(data []byte, maxCases int) ([]Case, error) {
	d := xml.NewDecoder(bytes.NewReader(sanitize(data)))
	d.Entity = xml.HTMLEntity
	d.CharsetReader = charsetReader

	var (
		cases    []Case
		suites   []string // names of the enclosing <testsuite>s, innermost last
		cur      *Case    // the <testcase> being read; nil outside one
		curDepth int      // the depth of cur's element
		// collect: cur's message comes from the text of the <failure> or
		// <error> being read, one level under cur.
		collect bool
		message []byte
		depth   int
		sawRoot bool
	)
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			// The decoder names what it could not read — an element, an
			// entity, the declared encoding — as long as the report has it.
			return nil, text.DecodeError("invalid JUnit XML", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxDepth {
				return nil, fmt.Errorf("invalid JUnit XML: elements nest deeper than %d levels", maxDepth)
			}
			name := t.Name.Local
			if !sawRoot {
				if name != "testsuites" && name != "testsuite" {
					return nil, ErrNotJUnit
				}
				sawRoot = true
			}
			switch {
			case cur == nil && name == "testsuite":
				suites = append(suites, attr(t, "name"))
			case cur == nil && name == "testcase":
				if len(cases) == maxCases {
					return nil, ErrTooManyCases
				}
				cur = &Case{
					Suite:    cmp.Or(attr(t, "classname"), innermost(suites)),
					Name:     attr(t, "name"),
					Duration: seconds(attr(t, "time")),
					Outcome:  Passed,
				}
				curDepth = depth
			case cur != nil && depth == curDepth+1 && (name == "failure" || name == "error"):
				// A case can report several; the first one is its message.
				if cur.Outcome != Failed {
					cur.Outcome = Failed
					cur.Message = attr(t, "message")
					collect = cur.Message == ""
					message = message[:0]
				}
			case cur != nil && depth == curDepth+1 && name == "skipped":
				if cur.Outcome == Passed {
					cur.Outcome = Skipped
				}
			}
		case xml.EndElement:
			switch {
			case collect && depth == curDepth+1:
				// The limit can fall inside a character; what is left of
				// one would not be text any more, so it goes.
				cur.Message = strings.TrimSpace(strings.ToValidUTF8(string(message), ""))
				collect = false
			case cur != nil && depth == curDepth:
				cases = append(cases, *cur)
				cur = nil
			case cur == nil && t.Name.Local == "testsuite" && len(suites) > 0:
				suites = suites[:len(suites)-1]
			}
			depth--
		case xml.CharData:
			if collect && len(message) < maxMessageBytes {
				message = append(message, t[:min(len(t), maxMessageBytes-len(message))]...)
			}
		}
	}
	if !sawRoot {
		return nil, ErrNotJUnit
	}
	return cases, nil
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

// innermost is the name of the nearest enclosing suite that has one.
func innermost(suites []string) string {
	for i := len(suites) - 1; i >= 0; i-- {
		if suites[i] != "" {
			return suites[i]
		}
	}
	return ""
}

// seconds reads a time attribute: seconds as a decimal number. Maven
// Surefire writes thousands separators in some locales ("1,234.567"), so
// commas are dropped when a decimal point is present. Anything unreadable,
// negative or not a number reads as zero.
func seconds(s string) time.Duration {
	if strings.Contains(s, ".") {
		s = strings.ReplaceAll(s, ",", "")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || f <= 0 {
		return 0
	}
	if f >= maxDuration.Seconds() {
		return maxDuration
	}
	return time.Duration(f * float64(time.Second))
}

// sanitize makes a report readable by encoding/xml, which refuses — with no
// lenient mode — invalid UTF-8 and the characters XML 1.0 forbids, raw or as
// character references: each forbidden character becomes a space and each
// invalid byte U+FFFD, in one pass. data is not modified, and comes back as
// it is when nothing needs changing, the usual case: a Go report writes every
// newline and quote as a reference, and a copy of tens of megabytes per
// upload would be for nothing.
func sanitize(data []byte) []byte {
	var out []byte // nil until something changes
	last := 0      // data[last:] is not yet in out
	replace := func(i, n int, with string) {
		if out == nil {
			out = make([]byte, 0, len(data))
		}
		out = append(append(out, data[last:i]...), with...)
		last = i + n
	}
	for i := 0; i < len(data); {
		switch b := data[i]; {
		case b == '&':
			n, allowed := charRef(data[i:])
			if n > 0 && !allowed {
				replace(i, n, " ")
			}
			i += max(n, 1)
		case b < utf8.RuneSelf:
			if !xmlChar(rune(b)) {
				replace(i, 1, " ")
			}
			i++
		default:
			r, n := utf8.DecodeRune(data[i:])
			switch {
			case r == utf8.RuneError && n == 1:
				replace(i, 1, "\uFFFD")
			case !xmlChar(r):
				replace(i, n, " ")
			}
			i += n
		}
	}
	if out == nil {
		return data
	}
	return append(out, data[last:]...)
}

// maxRefDigits bounds a character reference's digits: ten reach far past
// the last code point in either base, and no more need reading.
const maxRefDigits = 10

// charRef reads the numeric character reference ref starts with, "&#…;" or
// "&#x…;": its length, and whether XML allows the character it names. The
// length is 0 when ref starts with none — an entity, or a malformed
// reference, which the decoder then judges.
func charRef(ref []byte) (n int, allowed bool) {
	if len(ref) < 4 || ref[1] != '#' {
		return 0, false
	}
	i, base := 2, uint64(10)
	if ref[2] == 'x' {
		i, base = 3, 16
	}
	start := i
	var v uint64
	for ; i < len(ref) && ref[i] != ';'; i++ {
		d := digit(ref[i])
		if d >= base || i-start == maxRefDigits {
			return 0, false
		}
		v = v*base + d
	}
	if i == start || i == len(ref) {
		return 0, false
	}
	// The bound comes first, so the conversion to rune cannot wrap.
	return i + 1, v <= utf8.MaxRune && xmlChar(rune(v))
}

// digit is b's value as a hexadecimal digit, or 16 when it is none.
func digit(b byte) uint64 {
	switch {
	case '0' <= b && b <= '9':
		return uint64(b - '0')
	case 'a' <= b && b <= 'f':
		return uint64(b-'a') + 10
	case 'A' <= b && b <= 'F':
		return uint64(b-'A') + 10
	}
	return 16
}

// xmlChar reports whether XML 1.0 allows r in a document.
func xmlChar(r rune) bool {
	return r == '\t' || r == '\n' || r == '\r' ||
		r >= 0x20 && r <= 0xD7FF ||
		r >= 0xE000 && r <= 0xFFFD ||
		r >= 0x10000 && r <= utf8.MaxRune
}

// charsetReader lets a report declare an ASCII encoding, which UTF-8
// reads unchanged; encoding/xml itself accepts only UTF-8 declarations.
func charsetReader(label string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(label) {
	case "us-ascii", "ascii", "utf8":
		return in, nil
	}
	return nil, fmt.Errorf("unsupported encoding %s: write the report as UTF-8", text.Quote(label))
}
