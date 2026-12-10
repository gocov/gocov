package junit

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gocov/gocov/internal/text"
)

// A test report is whatever a CI job posts. FuzzParse holds Parse to what
// it promises for any bytes: it does not panic, it leaves its input alone,
// it stops at the limit it was given, every case it returns is one the
// pipeline can store, and a report it refuses is refused in an error of at
// most maxErrorLen bytes, however much of the report there is to repeat.
//
//	go test ./internal/junit -run '^$' -fuzz FuzzParse -fuzztime 1m -fuzzminimizetime 1x
//
// docs/development.md says why the last flag is there.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		`<?xml version="1.0" encoding="UTF-8"?><testsuites><testsuite name="pkg"><testcase classname="pkg" name="TestA" time="0.5"/><testcase name="TestB"><failure message="boom">trace</failure></testcase><testcase name="TestC"><skipped/></testcase></testsuite></testsuites>`,
		`<testsuite name="s"><testcase name="a" time="1,234.5"><error>no message attribute</error><failure message="second"/></testcase></testsuite>`,
		`<testsuite name="outer"><testsuite name=""><testcase name="nested"><system-out><failure/></system-out></testcase></testsuite></testsuite>`,
		`<testsuite name="s"><testcase name="a&#x110000;b&#4294967295;c&#0;d` + "\x00\xff" + `"/></testsuite>`,
		`<?xml version="1.0" encoding="US-ASCII"?><testsuite name="s"><testcase name="a" time="-1"/><testcase name="b" time="1e400"/><testcase name="c" time="NaN"/></testsuite>`,
		`<coverage line-rate="0.5"><packages/></coverage>`,
		`<?xml version="1.0"?>`,
		failureCutInsideACharacter, // which the fuzzer found
	} {
		f.Add([]byte(seed))
	}
	// Text as long as the longest error, where an error repeats it: whole,
	// it would make the error longer than that.
	for _, tc := range longTextReports {
		f.Add([]byte(tc.report(strings.Repeat("a", maxErrorLen))))
	}
	const limit = 8
	f.Fuzz(func(t *testing.T, data []byte) {
		before := bytes.Clone(data)
		cases, err := Parse(data, limit)
		if !bytes.Equal(data, before) {
			t.Fatal("Parse changed its input")
		}
		if err != nil {
			if cases != nil {
				t.Fatalf("cases came back with the error %.200v", err)
			}
			if n := len(err.Error()); n > maxErrorLen {
				t.Fatalf("an error of %d bytes, where the longest is %d: %.200v", n, maxErrorLen, err)
			}
			return
		}
		if len(cases) > limit {
			t.Fatalf("%d cases, past the limit of %d", len(cases), limit)
		}
		for _, c := range cases {
			for _, s := range []string{c.Suite, c.Name, c.Message} {
				if !text.Storable(s) {
					t.Fatalf("%q is not text a database can store", s)
				}
			}
			switch {
			case c.Outcome != Passed && c.Outcome != Failed && c.Outcome != Skipped:
				t.Fatalf("outcome %q", c.Outcome)
			case c.Duration < 0 || c.Duration > maxDuration:
				t.Fatalf("duration %v", c.Duration)
			case c.Message != "" && c.Outcome != Failed:
				t.Fatalf("a %s case carries the message %q", c.Outcome, c.Message)
			}
		}
	})
}
