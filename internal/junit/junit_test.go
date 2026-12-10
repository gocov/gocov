package junit

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	ms := time.Millisecond
	tests := []struct {
		name  string
		input string
		want  []Case
	}{
		{
			name: "gotestsum",
			input: `<?xml version="1.0" encoding="UTF-8"?>
<testsuites tests="3" failures="1" errors="0" time="1.230000">
	<testsuite tests="3" failures="1" time="1.230000" name="github.com/acme/widgets/store" timestamp="2026-12-08T10:00:00Z">
		<properties><property name="go.version" value="go1.27.4 linux/amd64"></property></properties>
		<testcase classname="github.com/acme/widgets/store" name="TestCreate" time="0.010000"></testcase>
		<testcase classname="github.com/acme/widgets/store" name="TestCreate/duplicate" time="1.200000">
			<failure message="Failed" type="">=== RUN   TestCreate/duplicate&#xA;    store_test.go:42: got 2 rows&#xA;</failure>
		</testcase>
		<testcase classname="github.com/acme/widgets/store" name="TestSlow" time="0.000000">
			<skipped message="=== RUN   TestSlow&#xA;    store_test.go:50: short mode&#xA;"></skipped>
		</testcase>
	</testsuite>
</testsuites>`,
			want: []Case{
				{Suite: "github.com/acme/widgets/store", Name: "TestCreate", Duration: 10 * ms, Outcome: Passed},
				{Suite: "github.com/acme/widgets/store", Name: "TestCreate/duplicate", Duration: 1200 * ms, Outcome: Failed, Message: "Failed"},
				{Suite: "github.com/acme/widgets/store", Name: "TestSlow", Outcome: Skipped},
			},
		},
		{
			name: "jest-junit, message only in the failure text",
			input: `<testsuites name="jest tests" tests="2" failures="1" time="0.5">
  <testsuite name="cart" tests="2" failures="1" time="0.5">
    <testcase classname="cart adds an item" name="cart adds an item" time="0.012"></testcase>
    <testcase classname="cart totals" name="cart totals" time="0.34">
      <failure>Error: expect(received).toBe(expected)

Expected: 3
Received: 2
    at Object.&lt;anonymous&gt; (cart.test.js:9:20)</failure>
    </testcase>
  </testsuite>
</testsuites>`,
			want: []Case{
				{Suite: "cart adds an item", Name: "cart adds an item", Duration: 12 * ms, Outcome: Passed},
				{Suite: "cart totals", Name: "cart totals", Duration: 340 * ms, Outcome: Failed,
					Message: "Error: expect(received).toBe(expected)\n\nExpected: 3\nReceived: 2\n    at Object.<anonymous> (cart.test.js:9:20)"},
			},
		},
		{
			name: "pytest, bare testsuite root, error counts as failed",
			input: `<?xml version="1.0" encoding="utf-8"?><testsuite name="pytest" errors="1" failures="0" skipped="1" tests="3" time="2.5">
<testcase classname="tests.test_api" name="test_login" time="0.75" />
<testcase classname="tests.test_api" name="test_fixture" time="0.001"><error message="failed on setup with &quot;KeyError&quot;">trace</error></testcase>
<testcase classname="tests.test_api" name="test_later" time="0"><skipped type="pytest.skip" message="later" /></testcase>
</testsuite>`,
			want: []Case{
				{Suite: "tests.test_api", Name: "test_login", Duration: 750 * ms, Outcome: Passed},
				{Suite: "tests.test_api", Name: "test_fixture", Duration: time.Millisecond, Outcome: Failed, Message: `failed on setup with "KeyError"`},
				{Suite: "tests.test_api", Name: "test_later", Outcome: Skipped},
			},
		},
		{
			name: "phpunit nested suites, classname missing falls back to the innermost named suite",
			input: `<testsuites>
  <testsuite name="" tests="2">
    <testsuite name="App\Tests\CartTest" file="tests/CartTest.php" tests="2">
      <testsuite name="">
        <testcase name="testAdd" class="App\Tests\CartTest" time="0.004"/>
      </testsuite>
      <testcase name="testTotal" time="2"/>
    </testsuite>
    <testcase name="testOrphan" time="1"/>
  </testsuite>
</testsuites>`,
			want: []Case{
				{Suite: `App\Tests\CartTest`, Name: "testAdd", Duration: 4 * ms, Outcome: Passed},
				{Suite: `App\Tests\CartTest`, Name: "testTotal", Duration: 2 * time.Second, Outcome: Passed},
				{Suite: "", Name: "testOrphan", Duration: time.Second, Outcome: Passed},
			},
		},
		{
			name: "failure beats skipped, first failure is the message",
			input: `<testsuite name="s">
  <testcase name="a" time="1"><skipped/><failure message="first"/><failure message="second"/></testcase>
</testsuite>`,
			want: []Case{{Suite: "s", Name: "a", Duration: time.Second, Outcome: Failed, Message: "first"}},
		},
		{
			name: "times: surefire thousands separator, junk, negative, huge",
			input: `<testsuite name="s">
  <testcase name="sep" time="1,234.5"/>
  <testcase name="junk" time="fast"/>
  <testcase name="neg" time="-3"/>
  <testcase name="nan" time="NaN"/>
  <testcase name="huge" time="1e12"/>
  <testcase name="none"/>
</testsuite>`,
			want: []Case{
				{Suite: "s", Name: "sep", Duration: 1234500 * ms, Outcome: Passed},
				{Suite: "s", Name: "junk", Outcome: Passed},
				{Suite: "s", Name: "neg", Outcome: Passed},
				{Suite: "s", Name: "nan", Outcome: Passed},
				{Suite: "s", Name: "huge", Duration: maxDuration, Outcome: Passed},
				{Suite: "s", Name: "none", Outcome: Passed},
			},
		},
		{
			name:  "ANSI codes raw and referenced, HTML entities, invalid UTF-8",
			input: "<testsuite name=\"s\"><testcase name=\"colour\x1b[31m\" time=\"1\"><failure message=\"&#x1b;[31mred&#27;[0m&nbsp;done &#233;\"/></testcase><testcase name=\"bad\xff\"/></testsuite>",
			want: []Case{
				{Suite: "s", Name: "colour [31m", Duration: time.Second, Outcome: Failed, Message: "[31mred [0m\u00a0done é"},
				{Suite: "s", Name: "bad\uFFFD", Outcome: Passed},
			},
		},
		{
			name:  "characters XML forbids though UTF-8 allows them, and references that are not numeric",
			input: "<testsuite name=\"s\"><testcase name=\"a\uFFFEb\uFFFFc &amp;#27; &#x41;&#66;\"/></testsuite>",
			want:  []Case{{Suite: "s", Name: "a b c &#27; AB", Outcome: Passed}},
		},
		{
			name:  "character references past the last code point",
			input: `<testsuite name="s"><testcase name="a&#x110000;b&#4294967295;c&#xFFFFFFFF;d"/></testsuite>`,
			want:  []Case{{Suite: "s", Name: "a b c d", Outcome: Passed}},
		},
		{
			name:  "ASCII declaration",
			input: `<?xml version="1.0" encoding="US-ASCII"?><testsuite name="s"><testcase name="a"/></testsuite>`,
			want:  []Case{{Suite: "s", Name: "a", Outcome: Passed}},
		},
		{
			name:  "a report with no cases",
			input: `<testsuites><testsuite name="empty" tests="0"/></testsuites>`,
			want:  nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse([]byte(tt.input), 100)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Parse =\n%#v\nwant\n%#v", got, tt.want)
			}
		})
	}
}

func TestParseRefuses(t *testing.T) {
	deep := "<testsuites>" + strings.Repeat("<testsuite>", maxDepth) + strings.Repeat("</testsuite>", maxDepth) + "</testsuites>"
	tests := []struct {
		name    string
		input   string
		max     int
		wantErr error  // matched with errors.Is when set
		wantMsg string // otherwise a substring of the error
	}{
		{name: "coverage report", input: `<coverage line-rate="0.5"><packages/></coverage>`, max: 10, wantErr: ErrNotJUnit},
		{name: "empty", input: "", max: 10, wantErr: ErrNotJUnit},
		{name: "only a declaration", input: `<?xml version="1.0"?>`, max: 10, wantErr: ErrNotJUnit},
		{name: "not XML", input: "ok  \tgithub.com/acme/widgets\t0.01s", max: 10, wantErr: ErrNotJUnit},
		{name: "too many cases", input: `<testsuite><testcase name="a"/><testcase name="b"/><testcase name="c"/></testsuite>`, max: 2, wantErr: ErrTooManyCases},
		{name: "unclosed", input: `<testsuite><testcase name="a">`, max: 10, wantMsg: "invalid JUnit XML"},
		{name: "mismatched", input: `<testsuite><testcase name="a"></testsuite>`, max: 10, wantMsg: "invalid JUnit XML"},
		{name: "too deep", input: deep, max: 10, wantMsg: "nest deeper"},
		{name: "unsupported encoding", input: `<?xml version="1.0" encoding="ISO-8859-9"?><testsuite/>`, max: 10, wantMsg: "write the report as UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.input), tt.max)
			switch {
			case err == nil:
				t.Fatal("Parse succeeded, want an error")
			case tt.wantErr != nil && !errors.Is(err, tt.wantErr):
				t.Errorf("Parse error = %v, want %v", err, tt.wantErr)
			case tt.wantErr == nil && !strings.Contains(err.Error(), tt.wantMsg):
				t.Errorf("Parse error = %v, want it to mention %q", err, tt.wantMsg)
			}
		})
	}
}

func TestParseKeepsTheStartOfALongFailureText(t *testing.T) {
	trace := strings.Repeat("x", 3*maxMessageBytes)
	got, err := Parse([]byte(`<testsuite><testcase name="a"><failure>`+trace+`</failure></testcase></testsuite>`), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0].Message) != maxMessageBytes {
		t.Errorf("message is %d bytes, want %d", len(got[0].Message), maxMessageBytes)
	}
}

// The limit is in bytes, and a cut inside a character would leave bytes
// that are not text: a database refuses them, and the upload with them.
var failureCutInsideACharacter = `<testsuite><testcase name="a"><failure>` +
	strings.Repeat("x", maxMessageBytes-1) + `é and the rest</failure></testcase></testsuite>`

func TestParseCutsALongFailureTextBetweenCharacters(t *testing.T) {
	got, err := Parse([]byte(failureCutInsideACharacter), 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Repeat("x", maxMessageBytes-1); got[0].Message != want {
		t.Errorf("message ends in %q, want the %d x's and nothing of the é", got[0].Message[len(got[0].Message)-8:], maxMessageBytes-1)
	}
}

func TestParseLeavesItsInputAlone(t *testing.T) {
	in := []byte("<testsuite><testcase name=\"a\x1b\"/></testsuite>")
	before := string(in)
	if _, err := Parse(in, 1); err != nil {
		t.Fatal(err)
	}
	if string(in) != before {
		t.Errorf("Parse modified its input: %q", in)
	}
}

// A clean report — a Go one writes every newline and quote as a character
// reference — is read where it lies, not copied.
func TestSanitizeLeavesACleanReportUncopied(t *testing.T) {
	in := []byte(`<testsuite><testcase name="a" time="1"><failure message="x&#xA;&#34;y&#39;é"/></testcase></testsuite>`)
	if out := sanitize(in); &out[0] != &in[0] {
		t.Error("sanitize copied a report that needed no change")
	}
}
