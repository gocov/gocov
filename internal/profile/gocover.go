package profile

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// GoParser parses Go cover profiles as written by `go test -coverprofile`:
//
//	mode: set|count|atomic
//	file.go:startLine.startCol,endLine.endCol numStmts count
type GoParser struct{}

type blockKey struct {
	startLine, startCol, endLine, endCol int
}

// Parse implements Parser. Duplicate blocks (from merged runs or count mode)
// are collapsed by summing their counts.
func (GoParser) Parse(r io.Reader) (*Profile, error) {
	files := map[string]map[blockKey]*Block{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	seenMode := false
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "mode:") {
			seenMode = true
			continue
		}
		if !seenMode {
			return nil, fmt.Errorf("line %d: profile must start with a mode line", lineNo)
		}
		path, b, err := parseGoLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		blocks := files[path]
		if blocks == nil {
			// Checked where a path is first seen, not on each of its lines.
			if err := checkPath(path); err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNo, err)
			}
			blocks = map[blockKey]*Block{}
			files[path] = blocks
		}
		key := blockKey{b.StartLine, b.StartCol, b.EndLine, b.EndCol}
		if existing, ok := blocks[key]; ok {
			existing.Count = addHits(existing.Count, b.Count)
		} else {
			blocks[key] = &b
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !seenMode {
		return nil, fmt.Errorf("empty profile: missing mode line")
	}

	p := &Profile{}
	for path, blocks := range files {
		f := File{Path: path, Blocks: make([]Block, 0, len(blocks))}
		for _, b := range blocks {
			f.Blocks = append(f.Blocks, *b)
		}
		slices.SortFunc(f.Blocks, comparePos)
		p.Files = append(p.Files, f)
	}
	slices.SortFunc(p.Files, func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
	return p, nil
}

// parseGoLine parses "path:startLine.startCol,endLine.endCol numStmts count".
// The path may contain colons, so the position spec is found from the last colon.
func parseGoLine(line string) (string, Block, error) {
	path, rest, ok := strings.CutLast(line, ":")
	if !ok || path == "" {
		return "", Block{}, fmt.Errorf("malformed line %s", quote(line))
	}

	fields := strings.Fields(rest)
	if len(fields) != 3 {
		return "", Block{}, fmt.Errorf("malformed line %s: want 'pos numStmts count'", quote(line))
	}
	start, end, ok := strings.Cut(fields[0], ",")
	if !ok {
		return "", Block{}, fmt.Errorf("malformed position %s", quote(fields[0]))
	}
	var b Block
	var err error
	if b.StartLine, b.StartCol, err = parsePos(start); err != nil {
		return "", Block{}, err
	}
	if b.EndLine, b.EndCol, err = parsePos(end); err != nil {
		return "", Block{}, err
	}
	if b.NumStmts, err = strconv.Atoi(fields[1]); err != nil {
		return "", Block{}, fmt.Errorf("malformed statement count %s", quote(fields[1]))
	}
	if b.Count, err = strconv.Atoi(fields[2]); err != nil {
		return "", Block{}, fmt.Errorf("malformed hit count %s", quote(fields[2]))
	}
	if b.NumStmts < 0 || b.Count < 0 {
		return "", Block{}, fmt.Errorf("negative value in line %s", quote(line))
	}
	if b.NumStmts > maxBlockStmts {
		return "", Block{}, fmt.Errorf("implausible statement count in %s", quote(line))
	}
	// Bogus line ranges would make every later block iteration (diff
	// coverage, source rendering) spin over billions of lines.
	if b.StartLine < 1 || b.EndLine < b.StartLine || b.EndLine > maxLineNumber {
		return "", Block{}, fmt.Errorf("implausible line range in %s", quote(line))
	}
	return path, b, nil
}

// maxLineNumber bounds line numbers accepted from coverage input; no real
// source file comes close.
const maxLineNumber = 5_000_000

// maxBlockStmts bounds the statements one block may claim, far above any
// real one, so that a report's totals cannot be made to overflow. It fits
// an int on every platform.
const maxBlockStmts = math.MaxInt32

func parsePos(s string) (line, col int, err error) {
	l, c, ok := strings.Cut(s, ".")
	if !ok {
		return 0, 0, fmt.Errorf("malformed position %s", quote(s))
	}
	if line, err = strconv.Atoi(l); err != nil {
		return 0, 0, fmt.Errorf("malformed position %s", quote(s))
	}
	if col, err = strconv.Atoi(c); err != nil {
		return 0, 0, fmt.Errorf("malformed position %s", quote(s))
	}
	return line, col, nil
}
