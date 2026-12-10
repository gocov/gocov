// Package profile defines the normalized coverage model shared by every
// coverage format, and the Parser interface that format-specific parsers
// implement. Nothing outside this package may depend on a concrete format.
package profile

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/gocov/gocov/internal/text"
)

// Block is a contiguous range of statements with a hit count. Line and
// column positions are 1-based; the end position is exclusive of the
// statement following the block, matching Go cover profile semantics.
type Block struct {
	StartLine int `json:"start_line"`
	StartCol  int `json:"start_col"`
	EndLine   int `json:"end_line"`
	EndCol    int `json:"end_col"`
	NumStmts  int `json:"num_stmts"`
	Count     int `json:"count"`
}

// File is the coverage data for a single source file.
type File struct {
	Path   string
	Blocks []Block
}

// Coverage returns the number of covered and total statements in the file.
func (f *File) Coverage() (covered, total int64) {
	for _, b := range f.Blocks {
		total += int64(b.NumStmts)
		if b.Count > 0 {
			covered += int64(b.NumStmts)
		}
	}
	return covered, total
}

// Profile is a parsed coverage profile normalized across formats.
type Profile struct {
	Files []File
}

// Coverage returns the number of covered and total statements in the profile.
func (p *Profile) Coverage() (covered, total int64) {
	for i := range p.Files {
		c, t := p.Files[i].Coverage()
		covered += c
		total += t
	}
	return covered, total
}

// Percent converts a covered/total statement pair to a percentage.
// A profile with no statements is 0% covered.
func Percent(covered, total int64) float64 {
	if total == 0 {
		return 0
	}
	return float64(covered) / float64(total) * 100
}

// Parser turns a raw coverage report into the normalized model.
// There is one implementation per format: go, lcov, jacoco, cobertura,
// clover, simplecov, opencover and xccov.
//
// A report is whatever its sender chose, megabytes of it, and the error
// that refuses one is sent back and logged. So an error repeats the
// report only through quote and decodeError, which keep it from growing
// with what it repeats.
type Parser interface {
	Parse(r io.Reader) (*Profile, error)
}

// detectWindow is how much of a report Detect reads.
const detectWindow = 64 * 1024

// Detect guesses the profile format from its content, so uploads do not
// have to name it explicitly. Returns "go", "lcov", "jacoco", "cobertura",
// "clover", "simplecov", "opencover", "xccov" or "" when unknown. Go cover
// profiles start with a "mode:" line; LCOV tracefiles consist of
// TN:/SF:/DA: records; JaCoCo XML reports have a <report> root (usually
// preceded by a JACOCO doctype); SimpleCov resultsets are JSON with a
// "coverage" key; OpenCover reports have a <CoverageSession> root; xccov
// archive reports are a JSON object of per-line entries with an
// "isExecutable" key. Clover and Cobertura both use a <coverage> root:
// Clover names itself in a clover attribute or wraps its data in
// <project>, Cobertura in a doctype or in <packages>/<sources>, and a bare
// <coverage> root with neither falls back to Cobertura.
func Detect(data []byte) string {
	// Every marker sits in a report's first lines, so only its head is
	// read — a window rather than a line limit, since some writers put a
	// whole report on one line.
	head := data[:min(len(data), detectWindow)]
	if detectXccov(head) {
		return "xccov"
	}
	sawCoverageRoot := false
	seen := 0
	for raw := range bytes.Lines(head) {
		if seen == 10 {
			break
		}
		line := strings.TrimSpace(string(raw))
		if line == "" {
			continue
		}
		seen++
		switch {
		case strings.HasPrefix(line, "mode:"):
			return "go"
		case strings.Contains(line, "<CoverageSession"):
			return "opencover"
		case strings.HasPrefix(line, "TN:"), strings.HasPrefix(line, "SF:"):
			return "lcov"
		case strings.Contains(line, "JACOCO"), strings.Contains(line, "<report"):
			return "jacoco"
		case strings.Contains(line, `"coverage":`):
			return "simplecov"
		case strings.Contains(line, "clover="), strings.Contains(line, "<project"):
			return "clover"
		case strings.Contains(line, "cobertura"), strings.Contains(line, "<packages"), strings.Contains(line, "<sources"):
			return "cobertura"
		case strings.Contains(line, "<coverage"):
			sawCoverageRoot = true
		case strings.HasPrefix(line, "<?xml"), strings.HasPrefix(line, "<!DOCTYPE"):
			// XML prolog: keep scanning for the root element.
		}
	}
	if sawCoverageRoot {
		return "cobertura"
	}
	return ""
}

// MaxPathLen is the longest file path, in bytes, a report may name. The
// path is part of the key a store keeps the file under (upload_files'
// primary key), which bounds it for the reason store.MaxBranchLen gives.
// The limit is as long as a path macOS takes at all (PATH_MAX), so no
// file a build measures comes near it, and well inside the key; Linux's
// PATH_MAX of 4096 would not be. Declared here and not in the store
// because the store imports this package.
const MaxPathLen = 1024

// checkPath says what keeps the pipeline from storing a report's file
// path, or nil: a path has to be there, to be text a database column holds
// — which a NUL byte and invalid UTF-8 are not — and to be no longer than
// MaxPathLen. A parser refuses a report with any other path, so the upload
// is answered as malformed rather than failing at the store. It is asked
// about a path as the profile will carry it, after a parser has trimmed,
// normalized or joined it: two halves that each fit can be too long whole.
func checkPath(p string) error {
	switch {
	case len(p) > MaxPathLen:
		// Its start is enough to find the file by, and the path may be
		// megabytes long.
		return fmt.Errorf("file path too long: want at most %d bytes, got %d (it starts %s)", MaxPathLen, len(p), quote(p))
	case p == "" || !text.Storable(p):
		return fmt.Errorf("malformed file path %s", quote(p))
	}
	return nil
}

// excerptLen is how many characters an error repeats of text that is
// longer than any path: enough to find it in the report by.
const excerptLen = 64

// quote is how an error repeats text of the report it refuses: a path, a
// line, a number that is none. The text is quoted as %q quotes it, so the
// error holds no NUL byte and nothing that is not UTF-8 for it, and is
// whole while it is no longer than a path may be (MaxPathLen): a path a
// report can have is named in full. Of longer text there is only the
// start, and an ellipsis after the closing quote.
func quote(s string) string {
	if len(s) <= MaxPathLen {
		return strconv.Quote(s)
	}
	return fmt.Sprintf("%.*q…", excerptLen, s)
}

// decodeError is a parser's error for a report its XML or JSON decoder
// could not read: the decoder's own, after what was being read. A decoder
// repeats the report too — the name of an element it did not expect, an
// attribute that is no number, the keys on the way to a value — so its
// message is held to the lengths quote keeps. Only to those: it is the
// decoder's wording and is not quoted, so what it repeats is there as the
// report had it. A message cut short stands in for the error it came from,
// which is then no longer wrapped.
func decodeError(what string, err error) error {
	if msg := err.Error(); len(msg) > MaxPathLen {
		return fmt.Errorf("%s: %.*s…", what, excerptLen, msg)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// addHits sums two hit counts without wrapping. A report merged from many
// runs can carry counts near the top of the range, and a sum that wrapped
// below zero would read as a line never hit. Only two counts that are not
// negative can wrap; a negative one, which a row stored before the parsers
// refused them may hold, is added as it is.
func addHits(a, b int) int {
	sum := a + b
	if a >= 0 && b >= 0 && sum < 0 {
		return math.MaxInt
	}
	return sum
}

// normalizePath turns a report path into the slash-separated form the
// rest of the pipeline matches on: Windows-generated reports use
// backslashes. Shared by the parsers that read paths verbatim from the
// report (cobertura, clover, simplecov, opencover, xccov).
func normalizePath(p string) string {
	return strings.TrimPrefix(strings.ReplaceAll(p, `\`, "/"), "./")
}
