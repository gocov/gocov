package profile

import (
	"math"
	"strings"
	"testing"
)

// What FuzzParsers' checks turned up, pinned by name: a report whose paths
// or counts the pipeline cannot keep is refused as malformed, where it used
// to be parsed and then fail at the store, or be stored as nonsense.
func TestParsersRefuseWhatCannotBeKept(t *testing.T) {
	for _, tc := range []struct {
		name, format, input, wantErr string
	}{
		{"a NUL byte in a Go path", "go",
			"mode: set\na\x00.go:1.1,2.2 1 1\n", "malformed line"},
		{"invalid UTF-8 in an LCOV path", "lcov",
			"TN:\nSF:\xff\xfe.js\nDA:1,1\nend_of_record\n", "malformed SF path"},
		{"a Cobertura filename that normalizes to nothing", "cobertura",
			`<coverage><packages><package><classes><class filename="./"><lines><line number="1" hits="1"/></lines></class></classes></package></packages></coverage>`,
			"malformed file path"},
		{"a NUL character in an xccov path", "xccov",
			`{"a\u0000.swift":[{"isExecutable":true,"line":1,"executionCount":1}]}`, "malformed file path"},
		{"a negative JaCoCo instruction count", "jacoco",
			`<report name="r"><package name="p"><sourcefile name="A.java"><line nr="1" mi="0" ci="-3"/></sourcefile></package></report>`,
			"negative instruction count"},
		{"a Go block of more statements than any file has", "go",
			"mode: set\na.go:1.1,2.2 9223372036854775807 1\n", "implausible statement count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			format, _ := Lookup(tc.format)
			p, err := format.Parser.Parse(strings.NewReader(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one mentioning %q (profile %+v)", err, tc.wantErr, p)
			}
		})
	}
}

// Hit counts that do not fit when summed stay at the top of the range
// rather than wrapping below zero, where the line would read as never hit.
func TestHitCountsDoNotWrap(t *testing.T) {
	for _, tc := range []struct{ name, format, input string }{
		{"LCOV records of one line", "lcov",
			"TN:\nSF:a.js\nDA:1,9223372036854775807\nDA:1,9223372036854775807\nend_of_record\n"},
		{"a Go block listed twice", "go",
			"mode: count\na.go:1.1,2.2 1 9223372036854775807\na.go:1.1,2.2 1 9223372036854775807\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			format, _ := Lookup(tc.format)
			p, err := format.Parser.Parse(strings.NewReader(tc.input))
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Files[0].Blocks[0].Count; got != math.MaxInt {
				t.Errorf("count = %d, want it held at %d", got, math.MaxInt)
			}
			if covered, total := p.Coverage(); covered != 1 || total != 1 {
				t.Errorf("coverage = %d of %d, want 1 of 1", covered, total)
			}
		})
	}
}
