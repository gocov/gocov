// The coverage files of one upload: reading them and settling what they
// have to share.

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gocov/gocov/internal/profile"
)

// profileFile is one coverage file of an upload, as read from disk.
type profileFile struct {
	Name string
	Data []byte
}

// readFiles reads the files an upload carries, each path once however
// often it is named, and returns the cleaned paths beside them, in order,
// for messages about a file.
func readFiles(paths []string) (read []string, files []profileFile, err error) {
	for _, path := range paths {
		if clean := filepath.Clean(path); !slices.Contains(read, clean) {
			read = append(read, clean)
		}
	}
	files = make([]profileFile, len(read))
	for i, path := range read {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		files[i] = profileFile{Name: filepath.Base(path), Data: data}
	}
	return read, files, nil
}

// loadProfiles reads the coverage files an upload carries and settles what
// they share: the format, given or detected from each file's content, and
// the prefix that maps their paths onto the repo's. The same file named
// twice counts once. goMod is where the Go module's path is read from.
//
// The files of one upload become one report under one format, so files of
// different formats are refused here, with the way out: each format is its
// own part. They share one prefix too. A prefix makes the server match
// paths exactly, which leaves every file outside it unmatched, so when
// several Go profiles are not all of go.mod's module (a profile per module
// of a monorepo) none is sent and the server matches paths by their
// endings instead; notice is told. A single file keeps the prefix it
// always got.
func loadProfiles(paths []string, format, pathPrefix, goMod string, git gitFunc, notice io.Writer) (files []profileFile, resolved, prefix string, err error) {
	var read []string
	if read, files, err = readFiles(paths); err != nil {
		return nil, "", "", err
	}
	for i, path := range read {
		is := cmp.Or(format, profile.Detect(files[i].Data))
		if is == "" {
			return nil, "", "", fmt.Errorf("could not detect the coverage format of %s: pass -format %s", path, strings.Join(profile.Names(), "|"))
		}
		if resolved = cmp.Or(resolved, is); is != resolved {
			return nil, "", "", fmt.Errorf("%s is %s where %s is %s: the files of one upload share a format, so upload each format with its own -part", path, is, read[0], resolved)
		}
	}

	if pathPrefix != "" {
		return files, resolved, pathPrefix, nil
	}
	f, known := profile.Lookup(resolved)
	switch {
	case resolved == "go":
		prefix = moduleFromGoMod(goMod)
		if prefix != "" && len(files) > 1 && !allUnder(f, files, prefix) {
			fmt.Fprintf(notice, "gocov: these profiles are not all of module %s (%s): sending no path prefix, the server matches their paths by their endings\n", prefix, goMod)
			prefix = ""
		}
	case known && f.AbsolutePaths:
		top := checkoutTop(git)
		prefix = reportPrefix(f, files[0].Data, top)
		for _, file := range files[1:] {
			if reportPrefix(f, file.Data, top) != prefix {
				prefix = ""
				break
			}
		}
	}
	return files, resolved, prefix, nil
}

// allUnder reports whether every path the files' reports name lies under
// prefix. A report that cannot be read counts as outside it: the server
// will say what is wrong with it.
func allUnder(f profile.Format, files []profileFile, prefix string) bool {
	for _, file := range files {
		paths, err := f.FilePaths(bytes.NewReader(file.Data))
		if err != nil {
			return false
		}
		for _, p := range paths {
			if !strings.HasPrefix(p, prefix+"/") {
				return false
			}
		}
	}
	return true
}
