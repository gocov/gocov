package profile

import (
	"errors"
	"fmt"
	"math"
	"strconv"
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
		"TN:\nSF:\xff\xfe.js\nDA:1,1\nend_of_record\n", "SF record: malformed file path"},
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

// oneFileReports writes, in each format, a report of one covered line in
// one file at path, for the tests that are about the path.
var oneFileReports = map[string]func(path string) string{
	"go":   func(path string) string { return "mode: set\n" + path + ":1.1,2.2 1 1\n" },
	"lcov": func(path string) string { return "TN:\nSF:" + path + "\nDA:1,1\nend_of_record\n" },
	"jacoco": func(path string) string {
		// JaCoCo names a file in two halves, which the parser joins.
		pkg, file, _ := strings.Cut(path, "/")
		return `<report name="r"><package name="` + pkg + `"><sourcefile name="` + file + `"><line nr="1" mi="0" ci="1"/></sourcefile></package></report>`
	},
	"cobertura": func(path string) string {
		return `<coverage><packages><package><classes><class filename="` + path + `"><lines><line number="1" hits="1"/></lines></class></classes></package></packages></coverage>`
	},
	"clover": func(path string) string {
		return `<coverage clover="4"><project><file name="f" path="` + path + `"><line num="1" type="stmt" count="1"/></file></project></coverage>`
	},
	"simplecov": func(path string) string { return `{"RSpec":{"coverage":{"` + path + `":{"lines":[1]}}}}` },
	"opencover": func(path string) string {
		return `<CoverageSession><Modules><Module><Files><File uid="1" fullPath="` + path + `"/></Files><Classes><Class><Methods><Method>` +
			`<FileRef uid="1"/><SequencePoints><SequencePoint vc="1" sl="1" el="1"/></SequencePoints></Method></Methods></Class></Classes></Module></Modules></CoverageSession>`
	},
	"xccov": func(path string) string {
		return `{"` + path + `":[{"isExecutable":true,"line":1,"executionCount":1}]}`
	},
}

// pathOfLen is a file path of n bytes, in a directory so that JaCoCo has
// its two halves.
func pathOfLen(n int) string {
	return "d/" + strings.Repeat("a", n-len("d/.x")) + ".x"
}

// Every parser refuses a path past MaxPathLen, which says why, and says
// that the path is too long; one of exactly that length is kept as it was
// written.
func TestParsersRefuseAPathThatIsTooLong(t *testing.T) {
	tooLong := func(path string) string {
		return fmt.Sprintf("file path too long: want at most %d bytes, got %d (it starts %q)", MaxPathLen, len(path), string([]rune(path)[:64]))
	}
	for _, format := range formats {
		report, ok := oneFileReports[format.Name]
		if !ok {
			t.Errorf("%s: no report in oneFileReports", format.Name)
			continue
		}
		longest, over := pathOfLen(MaxPathLen), pathOfLen(MaxPathLen+1)
		if p, err := format.Parser.Parse(strings.NewReader(report(longest))); err != nil || len(p.Files) != 1 || p.Files[0].Path != longest {
			t.Errorf("%s, the longest path: err = %v, want its one file kept under the path", format.Name, err)
		}
		if _, err := format.Parser.Parse(strings.NewReader(report(over))); err == nil || !strings.Contains(err.Error(), tooLong(over)) {
			t.Errorf("%s, one byte over: err = %v, want one saying %q", format.Name, err, tooLong(over))
		}
	}

	// JaCoCo's halves can each fit and be too long joined.
	half := strings.Repeat("a", MaxPathLen/2)
	if _, err := (JaCoCoParser{}).Parse(strings.NewReader(oneFileReports["jacoco"](half + "/" + half))); err == nil || !strings.Contains(err.Error(), "file path too long") {
		t.Errorf("jacoco, a package and a file that fit apart: err = %v, want the joined path refused", err)
	}

	// The limit counts bytes, which no parser does for itself, so once is
	// enough: a two-byte character makes a path of fewer characters than
	// the limit as long as it allows, and one of as many characters a byte
	// too long. The refusal is that and nothing else of the path.
	parse := func(path string) (*Profile, error) {
		return GoParser{}.Parse(strings.NewReader(oneFileReports["go"](path)))
	}
	fits, over := "é"+pathOfLen(MaxPathLen-2), "é"+pathOfLen(MaxPathLen-1)
	if p, err := parse(fits); err != nil || p.Files[0].Path != fits {
		t.Errorf("a path of %d bytes in fewer characters: err = %v, want it kept", len(fits), err)
	}
	if _, err := parse(over); err == nil || err.Error() != "line 2: "+tooLong(over) {
		t.Errorf("a path of %d bytes in %d characters: err = %v, want %q", len(over), MaxPathLen, err, "line 2: "+tooLong(over))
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

// maxErrorLen is the size no parser's error passes, whatever the report
// says. An error quotes at most two stretches of the report (SimpleCov's
// suite and file), each whole only while it is no longer than a path may
// be, and quoting makes at most four bytes of one ("\x00").
const maxErrorLen = 2*4*MaxPathLen + 256

// longTextReports are reports refused for something an error repeats from
// them — a line, a path, a name, a number that is none — one for each
// place a parser's error does, with long standing where that text is, at
// whatever length the test asks for. wantErr is in the error each gets, so
// that a report keeps reaching the place it was written for; Go's and
// LCOV's say which line of the report it is.
var longTextReports = []struct {
	format, wantErr string
	report          func(long string) string
}{
	{"go", "line 2: malformed line", func(long string) string { return "mode: set\n" + long + "\n" }},
	{"go", "line 2: malformed line", func(long string) string { return "mode: set\na.go:" + long + "\n" }},
	{"go", "line 2: malformed position", func(long string) string { return "mode: set\na.go:" + long + " 1 1\n" }},
	{"go", "line 2: malformed position", func(long string) string { return "mode: set\na.go:" + long + ",2.2 1 1\n" }},
	{"go", "line 2: malformed position", func(long string) string { return "mode: set\na.go:1.1,2." + long + " 1 1\n" }},
	{"go", "line 2: malformed statement count", func(long string) string { return "mode: set\na.go:1.1,2.2 " + long + " 1\n" }},
	{"go", "line 2: malformed hit count", func(long string) string { return "mode: set\na.go:1.1,2.2 1 " + long + "\n" }},
	{"go", "line 2: negative value", func(long string) string { return "mode: set\n" + long + ".go:1.1,2.2 1 -1\n" }},
	// "implausible" where an int is 64 bits, "malformed" where it is 32.
	{"go", "statement count", func(long string) string { return "mode: set\n" + long + ".go:1.1,2.2 2147483648 1\n" }},
	{"go", "line 2: implausible line range", func(long string) string { return "mode: set\n" + long + ".go:0.1,2.2 1 1\n" }},

	{"lcov", "line 2: malformed DA record", func(long string) string { return "SF:a.js\nDA:" + long + "\n" }},
	{"lcov", "line 2: malformed DA line number", func(long string) string { return "SF:a.js\nDA:" + long + ",1\n" }},
	{"lcov", "line 2: malformed DA hit count", func(long string) string { return "SF:a.js\nDA:1," + long + "\n" }},

	{"cobertura", "malformed line number", edited("cobertura", `number="1"`, `number="0"`)},
	{"cobertura", "negative hit count", edited("cobertura", `hits="1"`, `hits="-1"`)},
	{"clover", "malformed line number", edited("clover", `num="1"`, `num="0"`)},
	{"clover", "negative hit count", edited("clover", `count="1"`, `count="-1"`)},
	{"jacoco", "malformed line number", edited("jacoco", `nr="1"`, `nr="0"`)},
	{"jacoco", "negative instruction count", edited("jacoco", `ci="1"`, `ci="-1"`)},
	{"opencover", "malformed line range", edited("opencover", `sl="1"`, `sl="0"`)},
	{"opencover", "negative visit count", edited("opencover", `vc="1"`, `vc="-1"`)},
	{"simplecov", "negative hit count", edited("simplecov", `[1]`, `[-1]`)},
	{"simplecov", "unrecognized coverage entry", edited("simplecov", `{"lines":[1]}`, `"x"`)},
	{"simplecov", "unrecognized coverage entry", func(long string) string { return `{"` + long + `":{"coverage":{"a.rb":"x"}}}` }},
	{"xccov", "malformed line number", edited("xccov", `"line":1`, `"line":0`)},
	{"xccov", "negative execution count", edited("xccov", `"executionCount":1`, `"executionCount":-1`)},
	{"xccov", "xccov: file", edited("xccov", `[{"isExecutable":true,"line":1,"executionCount":1}]`, `"x"`)},

	// What a decoder says of a report it cannot read repeats the report
	// too: an element's name, an entity, an attribute that is no number.
	{"cobertura", "cobertura: ", func(long string) string { return "<" + long + "/>" }},
	{"cobertura", "cobertura: ", func(long string) string { return `<coverage><` + long + `></coverage>` }},
	{"cobertura", "cobertura: ", func(long string) string { return `<coverage a="&` + long + `;"/>` }},
	{"cobertura", "cobertura: ", func(long string) string {
		return strings.Replace(oneFileReports["cobertura"]("a.py"), `number="1"`, `number="`+long+`"`, 1)
	}},
	{"clover", "clover: ", func(long string) string { return "<" + long + "/>" }},
	{"clover", "clover: ", func(long string) string {
		return strings.Replace(oneFileReports["clover"]("a.php"), `num="1"`, `num="`+long+`"`, 1)
	}},
	{"jacoco", "jacoco: ", func(long string) string { return "<" + long + "/>" }},
	{"jacoco", "jacoco: ", func(long string) string {
		return strings.Replace(oneFileReports["jacoco"]("p/A.java"), `nr="1"`, `nr="`+long+`"`, 1)
	}},
	{"opencover", "opencover: ", func(long string) string { return "<" + long + "/>" }},
	{"opencover", "opencover: ", func(long string) string { return `<CoverageSession><` + long + `></CoverageSession>` }},
	{"opencover", "opencover: ", func(long string) string {
		return strings.Replace(oneFileReports["opencover"]("a.cs"), `sl="1"`, `sl="`+long+`"`, 1)
	}},
	// The JSON decoder names the keys on the way to what it could not take.
	{"simplecov", "simplecov: ", func(long string) string { return `{"` + long + `":1}` }},
	{"simplecov", "simplecov: ", func(long string) string { return `{"` + long + `":{"coverage":1}}` }},
	// And a number that does not fit, digit for digit.
	{"xccov", "xccov: ", func(long string) string {
		return strings.Replace(oneFileReports["xccov"]("a.swift"), `"line":1`, `"line":`+strings.Repeat("1", len(long)), 1)
	}},
}

// edited is a longTextReports report: the format's report of one file at
// the long path, with one stretch of it replaced.
func edited(format, old, replacement string) func(long string) string {
	return func(long string) string {
		// In a directory, for JaCoCo's two halves.
		return strings.Replace(oneFileReports[format]("d/"+long), old, replacement, 1)
	}
}

// A report can be megabytes of one path, one line or one number, and the
// error that refuses it is sent back and logged: it says what is wrong and
// how the text starts, and does not grow with the report.
func TestParserErrorsDoNotGrowWithTheReport(t *testing.T) {
	// Just under the longest line the Go parser reads.
	long := strings.Repeat("a", 1_000_000)
	check := func(t *testing.T, what string, err error, wantErr string) {
		t.Helper()
		switch {
		case err == nil || !strings.Contains(err.Error(), wantErr):
			t.Errorf("%s: err = %.200v, want one mentioning %q", what, err, wantErr)
		case len(err.Error()) > maxErrorLen:
			t.Errorf("%s: an error of %d bytes, want at most %d: %.200v", what, len(err.Error()), maxErrorLen, err)
		}
	}
	tested := map[string]bool{}
	for _, tc := range longTextReports {
		format, _ := Lookup(tc.format)
		tested[tc.format] = true
		report := tc.report(long)
		_, err := format.Parser.Parse(strings.NewReader(report))
		check(t, tc.format+", "+tc.wantErr, err, tc.wantErr)
		// The listing of a report's paths reads it with the same decoder.
		if format.Paths == nil {
			continue
		}
		if _, err := format.Paths(strings.NewReader(report)); err != nil {
			check(t, tc.format+" paths, "+tc.wantErr, err, tc.format+": ")
		}
	}
	for _, format := range formats {
		if !tested[format.Name] {
			t.Errorf("%s: no report in longTextReports", format.Name)
		}
		// The path itself, which every parser refuses for its length.
		if report, ok := oneFileReports[format.Name]; ok {
			_, err := format.Parser.Parse(strings.NewReader(report("d/" + long)))
			check(t, format.Name+", a path too long", err, "file path too long")
		}
	}

	// SimpleCov counts a file's lines before it reads them, which only a
	// report of more lines than any file has gets to: 24 MB of it, and
	// seconds to read under the race detector.
	if !testing.Short() {
		tooMany := `{"RSpec":{"coverage":{"` + long + `":[` + strings.Repeat("null,", maxLineNumber) + `null]}}}`
		_, err := SimpleCovParser{}.Parse(strings.NewReader(tooMany))
		check(t, "simplecov, too many lines", err, "too many lines")
	}

	// The longest error there is: both of the stretches SimpleCov's
	// repeats, each as long as is repeated whole and of nothing but
	// characters that take the most room quoted.
	worst := strings.Repeat(`\u0001`, MaxPathLen)
	_, err := SimpleCovParser{}.Parse(strings.NewReader(`{"` + worst + `":{"coverage":{"` + worst + `":"x"}}}`))
	check(t, "simplecov, a suite and a file of control characters", err, "unrecognized coverage entry")
	if err != nil && len(err.Error()) < 2*4*MaxPathLen {
		t.Errorf("simplecov, a suite and a file of control characters: an error of %d bytes, want both repeated whole", len(err.Error()))
	}
}

// What an error repeats is there whole while it could be a path: the file
// a bad line is in is named in full, and so is the line of a Go profile or
// an LCOV tracefile, after its number in the report.
func TestParserErrorsQuoteWhatFits(t *testing.T) {
	path := pathOfLen(MaxPathLen)
	for _, tc := range []struct{ format, input, want string }{
		{"cobertura", edited("cobertura", `number="1"`, `number="0"`)(strings.TrimPrefix(path, "d/")),
			`cobertura: malformed line number 0 in "` + path + `"`},
		{"jacoco", `<report name="r"><package name="com/example"><sourcefile name="A.java"><line nr="7" mi="0" ci="-1"/></sourcefile></package></report>`,
			`jacoco: negative instruction count in "com/example/A.java" line 7`},
		{"go", "mode: set\n\na.go:0.1,2.2 1 1\n", `line 3: implausible line range in "a.go:0.1,2.2 1 1"`},
		{"lcov", "TN:\nSF:a.js\nDA:1,1\nDA:x,1\n", `line 4: malformed DA line number "x"`},
	} {
		format, _ := Lookup(tc.format)
		if _, err := format.Parser.Parse(strings.NewReader(tc.input)); err == nil || err.Error() != tc.want {
			t.Errorf("%s: err = %v, want %s", tc.format, err, tc.want)
		}
	}
}

// An error repeats a report's text in quotes, with what does not print
// escaped: whole while it is no longer than a path may be, and otherwise
// its first characters, however many bytes those are.
func TestQuote(t *testing.T) {
	longest := strings.Repeat("é", MaxPathLen/2)
	for _, tc := range []struct{ name, in, want string }{
		{"a path", "src/app.py", `"src/app.py"`},
		{"nothing", "", `""`},
		{"a NUL byte and bytes that are not UTF-8", "a\x00b\xff\xfe", `"a\x00b\xff\xfe"`},
		{"a quote and a newline", "a\"b\n", `"a\"b\n"`},
		{"as long as a path may be", longest, `"` + longest + `"`},
		{"a byte longer", longest + "x", `"` + strings.Repeat("é", excerptLen) + `"…`},
		{"longer, and not UTF-8", strings.Repeat("\xff", MaxPathLen+1), `"` + strings.Repeat(`\xff`, excerptLen) + `"…`},
	} {
		if got := quote(tc.in); got != tc.want {
			t.Errorf("%s: quote = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// A decoder's error is passed on under the name of what was being read,
// and can still be told for what it is. One that repeats more of the
// report than a path's length is cut to its start, and is then only text.
func TestDecodeError(t *testing.T) {
	short := &strconv.NumError{Func: "ParseInt", Num: "x", Err: strconv.ErrSyntax}
	if err := decodeError("clover", short); err.Error() != `clover: strconv.ParseInt: parsing "x": invalid syntax` || !errors.Is(err, strconv.ErrSyntax) {
		t.Errorf("a short error: %v, want it whole and wrapped", err)
	}
	long := &strconv.NumError{Func: "ParseInt", Num: strings.Repeat("é", MaxPathLen), Err: strconv.ErrSyntax}
	want := `clover: strconv.ParseInt: parsing "` + strings.Repeat("é", excerptLen-len(`strconv.ParseInt: parsing "`)) + "…"
	if err := decodeError("clover", long); err.Error() != want || errors.Is(err, strconv.ErrSyntax) {
		t.Errorf("a long error: %.200v, want %s, and not wrapped", err, want)
	}
}
