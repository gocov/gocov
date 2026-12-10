package profile

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// A report is whatever a CI job posts, and a fork's pull request can post
// one without a token, so every parser reads untrusted bytes. FuzzParsers
// gives all of them the same input, whatever format it resembles: none may
// panic, and a report one of them accepts has to come out as a profile the
// rest of the pipeline can store and count.
//
//	go test ./internal/profile -run '^$' -fuzz FuzzParsers -fuzztime 1m -fuzzminimizetime 1x
//
// Keep the last flag: without it a failure found near the end of the time
// is still being minimized when the time runs out, and the run says PASS.
func FuzzParsers(f *testing.F) {
	for _, seed := range []string{
		"mode: set\nexample.com/m/a.go:10.2,12.3 2 1\nexample.com/m/a.go:14.2,15.3 3 0\n",
		"mode: count\nC:/work/a.go:1.1,2.2 1 7\nC:/work/a.go:1.1,2.2 1 9\n",
		"TN:\nSF:./src/app.js\nFN:3,handler\nDA:1,1\nDA:2,0\nDA:3,5,abc\nend_of_record\nSF:src/b.js\nDA:1,0\nend_of_record\n",
		cloverPHPUnitSample, cloverIstanbulSample, coberturaSample, jacocoSample, openCoverSample,
		simplecovModernSample, simplecovLegacySample, xccovSample,
		// What the checks below were written against: a path a database
		// cannot hold, a path that normalizes to nothing, counts whose sum
		// does not fit, and a count below zero.
		"mode: set\na\x00.go:1.1,2.2 1 1\n",
		"TN:\nSF:\xff\xfe.js\nDA:1,1\nend_of_record\n",
		`<coverage><packages><package><classes><class filename="./"><lines><line number="1" hits="1"/></lines></class></classes></package></packages></coverage>`,
		"TN:\nSF:a.js\nDA:1,9223372036854775807\nDA:1,9223372036854775807\nend_of_record\n",
		`<report name="r"><package name="p"><sourcefile name="A.java"><line nr="1" mi="0" ci="-3"/></sourcefile></package></report>`,
		`{"a\u0000.swift":[{"isExecutable":true,"line":1,"executionCount":1}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if name := Detect(data); name != "" {
			if _, ok := Lookup(name); !ok {
				t.Fatalf("Detect = %q, which is no registered format", name)
			}
		}
		for _, format := range formats {
			p, err := format.Parser.Parse(bytes.NewReader(data))
			if err != nil {
				if p != nil {
					t.Fatalf("%s: a profile came back with the error %v", format.Name, err)
				}
				continue
			}
			checkProfile(t, format.Name, p)

			// The cheap path listing reads the same report: a file the
			// parser found has to be one it lists.
			if format.Paths == nil {
				continue
			}
			paths, err := format.Paths(bytes.NewReader(data))
			if err != nil {
				continue
			}
			for _, file := range p.Files {
				if !slices.Contains(paths, file.Path) {
					t.Fatalf("%s: parsed %q, which Paths does not list (%q)", format.Name, file.Path, paths)
				}
			}
		}
	})
}

// checkProfile holds a parsed profile to what the model promises whoever
// reads it: files in path order, each once, under a path a text column can
// store; blocks on plausible lines with counts that are not negative; and
// totals that add up.
func checkProfile(t *testing.T, format string, p *Profile) {
	t.Helper()
	if p == nil {
		t.Fatalf("%s: no profile and no error", format)
	}
	for i, file := range p.Files {
		switch {
		case file.Path == "":
			t.Fatalf("%s: a file with no path", format)
		case !utf8.ValidString(file.Path) || strings.ContainsRune(file.Path, 0):
			t.Fatalf("%s: path %q is not text a database can store", format, file.Path)
		case i > 0 && p.Files[i-1].Path >= file.Path:
			t.Fatalf("%s: files out of order or repeated: %q then %q", format, p.Files[i-1].Path, file.Path)
		}
		for _, b := range file.Blocks {
			if b.StartLine < 1 || b.EndLine < b.StartLine || b.EndLine > maxLineNumber {
				t.Fatalf("%s: %s: implausible lines %d-%d", format, file.Path, b.StartLine, b.EndLine)
			}
			if b.NumStmts < 0 || b.Count < 0 {
				t.Fatalf("%s: %s line %d: %d statements, hit %d times", format, file.Path, b.StartLine, b.NumStmts, b.Count)
			}
		}
	}
	if covered, total := p.Coverage(); covered < 0 || covered > total {
		t.Fatalf("%s: %d of %d statements covered", format, covered, total)
	}
}
