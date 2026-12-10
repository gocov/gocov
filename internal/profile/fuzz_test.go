package profile

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/gocov/gocov/internal/text"
)

// A report is whatever a CI job posts, and a fork's pull request can post
// one without a token, so every parser reads untrusted bytes. FuzzParsers
// gives all of them the same input, whatever format it resembles: none may
// panic, a report one of them accepts has to come out as a profile the
// rest of the pipeline can store, count and merge, and one it refuses is
// refused in an error of at most maxErrorLen bytes, however much of the
// report there is to repeat.
//
//	go test ./internal/profile -run '^$' -fuzz FuzzParsers -fuzztime 1m -fuzzminimizetime 1x
//
// docs/development.md says why the last flag is there.
func FuzzParsers(f *testing.F) {
	for _, seed := range []string{
		"mode: set\nexample.com/m/a.go:10.2,12.3 2 1\nexample.com/m/a.go:14.2,15.3 3 0\n",
		"mode: count\nC:/work/a.go:1.1,2.2 1 7\nC:/work/a.go:1.1,2.2 1 9\nC:/work/a.go:1.1,3.3 2 0\n",
		"TN:\nSF:./src/app.js\nFN:3,handler\nDA:1,1\nDA:2,0\nDA:3,5,abc\nend_of_record\nSF:src/b.js\nDA:1,0\nend_of_record\n",
		cloverPHPUnitSample, cloverIstanbulSample, coberturaSample, jacocoSample, openCoverSample,
		simplecovModernSample, simplecovLegacySample, xccovSample,
	} {
		f.Add([]byte(seed))
	}
	for _, tc := range malformedReports {
		f.Add([]byte(tc.input))
	}
	for _, tc := range wrappingCounts {
		f.Add([]byte(tc.input))
	}
	// A path one byte too long: a mutation away from the longest kept.
	// In the registry's order, so that a seed keeps its number.
	for _, format := range formats {
		if report, ok := oneFileReports[format.Name]; ok {
			f.Add([]byte(report(pathOfLen(MaxPathLen + 1))))
		}
	}
	// Text as long as the longest error, where an error repeats it: whole,
	// it would make the error longer than that.
	for _, tc := range longTextReports {
		f.Add([]byte(tc.report(strings.Repeat("a", maxErrorLen))))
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
					t.Fatalf("%s: a profile came back with the error %.200v", format.Name, err)
				}
				checkError(t, format.Name, err)
				continue
			}
			checkProfile(t, format.Name, p)
			// Parts of one commit are merged, and so are the files of one
			// upload: what holds for a report has to hold for two of it.
			checkProfile(t, format.Name+", merged with itself", Merge(p, p))

			// The cheap path listing reads the same report: a file the
			// parser found has to be one it lists.
			if format.Paths == nil {
				continue
			}
			paths, err := format.Paths(bytes.NewReader(data))
			if err != nil {
				checkError(t, format.Name+" paths", err)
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

// checkError holds a parser's error to the size it promises whoever is
// sent it.
func checkError(t *testing.T, what string, err error) {
	t.Helper()
	if n := len(err.Error()); n > maxErrorLen {
		t.Fatalf("%s: an error of %d bytes, where the longest is %d: %.200v", what, n, maxErrorLen, err)
	}
}

// checkProfile holds a profile to what the model promises whoever reads
// it: files in path order, each once, under a path a text column can store
// and the key the store files it under can hold (MaxPathLen); blocks in
// the order a merge leaves them, on plausible lines, with counts that are
// not negative; and totals that add up.
func checkProfile(t *testing.T, what string, p *Profile) {
	t.Helper()
	if p == nil {
		t.Fatalf("%s: no profile and no error", what)
	}
	for i, file := range p.Files {
		switch {
		case file.Path == "":
			t.Fatalf("%s: a file with no path", what)
		case !text.Storable(file.Path):
			t.Fatalf("%s: path %q is not text a database can store", what, file.Path)
		case len(file.Path) > MaxPathLen:
			t.Fatalf("%s: a path of %d bytes, where the store keeps at most %d: %.80q", what, len(file.Path), MaxPathLen, file.Path)
		case i > 0 && p.Files[i-1].Path >= file.Path:
			t.Fatalf("%s: files out of order or repeated: %q then %q", what, p.Files[i-1].Path, file.Path)
		case !Canonical(file.Blocks):
			t.Fatalf("%s: %s: blocks out of merge order or repeated: %+v", what, file.Path, file.Blocks)
		}
		for _, b := range file.Blocks {
			if b.StartLine < 1 || b.EndLine < b.StartLine || b.EndLine > maxLineNumber {
				t.Fatalf("%s: %s: implausible lines %d-%d", what, file.Path, b.StartLine, b.EndLine)
			}
			if b.NumStmts < 0 || b.Count < 0 {
				t.Fatalf("%s: %s line %d: %d statements, hit %d times", what, file.Path, b.StartLine, b.NumStmts, b.Count)
			}
		}
	}
	if covered, total := p.Coverage(); covered < 0 || covered > total {
		t.Fatalf("%s: %d of %d statements covered", what, covered, total)
	}
}
