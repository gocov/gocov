package profile

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// malformedReports are reports a parser used to accept although the
// pipeline cannot keep what they say: FuzzParsers' checks turned each up.
// They are refused now, and seed the fuzzer.
var malformedReports = []struct {
	name, format, input, wantErr string
}{
	{"a NUL byte in a Go path", "go",
		"mode: set\na\x00.go:1.1,2.2 1 1\n", "malformed file path"},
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
	// Past the bound where an int is 64 bits, unreadable where it is 32.
	{"a Go block of more statements than any file has", "go",
		"mode: set\na.go:1.1,2.2 2147483648 1\n", "statement count"},
}

func TestParsersRefuseWhatCannotBeKept(t *testing.T) {
	for _, tc := range malformedReports {
		t.Run(tc.name, func(t *testing.T) {
			format, _ := Lookup(tc.format)
			p, err := format.Parser.Parse(strings.NewReader(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one mentioning %q (profile %+v)", err, tc.wantErr, p)
			}
		})
	}
}

// wrappingCounts are reports whose hit counts do not fit when summed.
var wrappingCounts = []struct{ name, format, input string }{
	{"LCOV records of one line", "lcov",
		fmt.Sprintf("TN:\nSF:a.js\nDA:1,%[1]d\nDA:1,%[1]d\nend_of_record\n", math.MaxInt)},
	{"a Go block listed twice", "go",
		fmt.Sprintf("mode: count\na.go:1.1,2.2 1 %[1]d\na.go:1.1,2.2 1 %[1]d\n", math.MaxInt)},
}

// Hit counts that do not fit when summed stay at the top of the range
// rather than wrapping below zero, where the line would read as never hit:
// in one report, and again when two reports are merged.
func TestHitCountsDoNotWrap(t *testing.T) {
	for _, tc := range wrappingCounts {
		t.Run(tc.name, func(t *testing.T) {
			format, _ := Lookup(tc.format)
			p, err := format.Parser.Parse(strings.NewReader(tc.input))
			if err != nil {
				t.Fatal(err)
			}
			for what, got := range map[string]*Profile{"parsed": p, "merged with itself": Merge(p, p)} {
				if count := got.Files[0].Blocks[0].Count; count != math.MaxInt {
					t.Errorf("%s: count = %d, want it held at %d", what, count, math.MaxInt)
				}
				if covered, total := got.Coverage(); covered != 1 || total != 1 {
					t.Errorf("%s: coverage = %d of %d, want 1 of 1", what, covered, total)
				}
			}
		})
	}
}

// Rows stored before the parsers refused a negative count can hold one,
// and a merge reads them: such a count is added as it is, not taken for a
// sum that wrapped.
func TestAddHitsOnlyHoldsASumThatWrapped(t *testing.T) {
	for _, tc := range []struct{ a, b, want int }{
		{2, 3, 5},
		{math.MaxInt, 1, math.MaxInt},
		{math.MaxInt, math.MaxInt, math.MaxInt},
		{5, -3, 2},
		{-3, 5, 2},
		{-3, -4, -7},
	} {
		if got := addHits(tc.a, tc.b); got != tc.want {
			t.Errorf("addHits(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// Two Go blocks may start at one position and end at different ones. The
// parser used to order blocks by their start alone, so these came out in
// either order, and not always in the order a merge leaves them.
func TestGoBlocksComeOutInMergeOrder(t *testing.T) {
	const input = "mode: set\na.go:1.1,9.9 3 1\na.go:1.1,2.2 1 0\na.go:1.1,5.5 2 1\n"
	for range 20 { // the old order came from map iteration
		p, err := GoParser{}.Parse(strings.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		if !Canonical(p.Files[0].Blocks) {
			t.Fatalf("blocks out of merge order: %+v", p.Files[0].Blocks)
		}
	}
}
