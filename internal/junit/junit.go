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
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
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
func Parse(data []byte, maxCases int) ([]Case, error) {
	d := xml.NewDecoder(bytes.NewReader(sanitize(data)))
	d.Entity = xml.HTMLEntity
	d.CharsetReader = charsetReader

	var (
		cases     []Case
		suites    []string // names of the enclosing <testsuite>s, innermost last
		cur       *Case    // the <testcase> being read; nil outside one
		curDepth  int      // the depth of cur's element
		collect   bool     // cur's message comes from the text being read
		text      []byte
		depth     int
		sawRoot   bool
		failDepth int // the depth of the <failure>/<error> being collected
	)
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid JUnit XML: %w", err)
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
					failDepth = depth
					text = text[:0]
				}
			case cur != nil && depth == curDepth+1 && name == "skipped":
				if cur.Outcome == Passed {
					cur.Outcome = Skipped
				}
			}
		case xml.EndElement:
			switch {
			case cur != nil && depth == failDepth && collect:
				cur.Message = strings.TrimSpace(string(text))
				collect = false
			case cur != nil && depth == curDepth:
				cases = append(cases, *cur)
				cur = nil
			case cur == nil && t.Name.Local == "testsuite" && len(suites) > 0:
				suites = suites[:len(suites)-1]
			}
			depth--
		case xml.CharData:
			if collect && len(text) < maxMessageBytes {
				text = append(text, t[:min(len(t), maxMessageBytes-len(text))]...)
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

// charRefRe matches a numeric character reference.
var charRefRe = regexp.MustCompile(`&#(?:x([0-9a-fA-F]{1,8})|([0-9]{1,10}));`)

// sanitize makes a report readable by encoding/xml, which refuses (with
// no lenient mode) the characters XML 1.0 forbids, raw or referenced, and
// invalid UTF-8. data is not modified; a copy is made only when needed.
func sanitize(data []byte) []byte {
	if !utf8.Valid(data) {
		data = bytes.ToValidUTF8(data, []byte("\uFFFD"))
	}
	copied := false
	for i, b := range data {
		// The forbidden ASCII controls; none can be part of a multi-byte
		// UTF-8 sequence, so replacing the byte is safe.
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			if !copied {
				data = bytes.Clone(data)
				copied = true
			}
			data[i] = ' '
		}
	}
	if !bytes.Contains(data, []byte("&#")) {
		return data
	}
	return charRefRe.ReplaceAllFunc(data, func(ref []byte) []byte {
		m := charRefRe.FindSubmatch(ref)
		var n uint64
		var err error
		if len(m[1]) > 0 {
			n, err = strconv.ParseUint(string(m[1]), 16, 32)
		} else {
			n, err = strconv.ParseUint(string(m[2]), 10, 32)
		}
		// A number past the last code point is no character at all; the
		// bound also keeps the conversion to rune from wrapping.
		if err == nil && n <= utf8.MaxRune && xmlChar(rune(n)) {
			return ref
		}
		return []byte(" ")
	})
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
	return nil, fmt.Errorf("unsupported encoding %q: write the report as UTF-8", label)
}
