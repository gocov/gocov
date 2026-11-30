package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	blobmem "github.com/gocov/gocov/internal/blobstore/memory"
	"github.com/gocov/gocov/internal/server"
	"github.com/gocov/gocov/internal/store"
	storemem "github.com/gocov/gocov/internal/store/memory"
)

// Go profiles for the uploads that carry several files.
const (
	// a.go, 4 of 4 statements.
	goProfileA = "mode: set\nexample.com/m/a.go:1.1,5.2 4 1\n"
	// b.go, 0 of 4 statements.
	goProfileB = "mode: set\nexample.com/m/b.go:1.1,5.2 4 0\n"
	// A file of another module.
	goProfileOther = "mode: set\nexample.com/other/c.go:1.1,5.2 4 1\n"
	lcovProfile    = "TN:\nSF:src/a.js\nDA:1,1\nDA:2,0\nend_of_record\n"
)

// writeFiles puts each named content under one scratch directory and
// returns the directory.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fileFieldServer stands in for an upload endpoint: it notes the file
// fields of every request, each as "field=filename" in the order sent, and
// leaves the answer to respond.
func fileFieldServer(t *testing.T, respond http.HandlerFunc) (*httptest.Server, *[]string) {
	t.Helper()
	var fields []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		for _, field := range slices.Sorted(maps.Keys(r.MultipartForm.File)) {
			for _, h := range r.MultipartForm.File[field] {
				fields = append(fields, field+"="+h.Filename)
			}
		}
		respond(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &fields
}

// Several files given to one `gocov upload` are one upload: the server
// merges them into one report, where one upload per file would leave only
// the last one standing in the part.
func TestUploadSeveralFilesEndToEnd(t *testing.T) {
	st := storemem.New()
	repo := &store.Repo{Slug: "acme/widgets", Token: "tok", DefaultBranch: "main", Forge: "bitbucket"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(server.Config{Store: st, Blobs: blobmem.New(), BaseURL: "http://example"}))
	defer srv.Close()
	noGitHubIDToken(t)

	dir := writeFiles(t, map[string]string{"a.out": goProfileA, "b.out": goProfileB})
	a, b := filepath.Join(dir, "a.out"), filepath.Join(dir, "b.out")
	// a.out is named twice, once the long way round: it counts once.
	err := run([]string{"upload", "-server", srv.URL, "-token", "tok", "-repo", "acme/widgets",
		"-commit", "abc123", "-branch", "main", a, b, filepath.Join(dir, ".", "a.out")})
	if err != nil {
		t.Fatal(err)
	}
	uploads, err := st.ListUploads(t.Context(), repo.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(uploads) != 1 {
		t.Fatalf("stored %d uploads, want the one", len(uploads))
	}
	if u := uploads[0]; u.CoveredStmts != 4 || u.TotalStmts != 8 || u.Meta.ProfileCount != 2 || u.Meta.ProfileName != "2 files: a.out, b.out" {
		t.Errorf("upload = %d/%d, %d files %q; want 4/8 from the two files", u.CoveredStmts, u.TotalStmts, u.Meta.ProfileCount, u.Meta.ProfileName)
	}
}

// A server from before uploads of several files reads the `profile` field
// alone. Sent several, it finds none and says so; the CLI says what that
// means and what to do, in place of the server's words.
func TestUploadSeveralFilesToAnOlderServer(t *testing.T) {
	srv, fields := fileFieldServer(t, func(w http.ResponseWriter, r *http.Request) {
		if _, _, err := r.FormFile("profile"); err == nil {
			t.Error("the older server was handed a profile field, and would have kept that one file")
		}
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "missing file field: profile"})
	})
	noGitHubIDToken(t)

	dir := writeFiles(t, map[string]string{"a.out": goProfileA, "b.out": goProfileB})
	err := run([]string{"upload", "-server", srv.URL, "-token", "tok", "-repo", "acme/widgets",
		"-commit", "abc123", "-branch", "main", filepath.Join(dir, "a.out"), filepath.Join(dir, "b.out")})
	if err == nil || !strings.Contains(err.Error(), "takes one coverage file per upload") || exitStatus(err) != 1 {
		t.Errorf("run = %v (exit %d), want the one-file-per-upload message and exit 1", err, exitStatus(err))
	}
	if want := []string{"profiles=a.out", "profiles=b.out"}; !slices.Equal(*fields, want) {
		t.Errorf("file fields sent = %v, want %v", *fields, want)
	}
}

// One file still travels as `profile`, the field every server reads.
func TestUploadOneFileKeepsItsField(t *testing.T) {
	srv, fields := fileFieldServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1,"total_pct":100,"covered_stmts":4,"total_stmts":4,"gate_failed":false}`))
	})
	if _, err := upload(uploadRequest{Server: srv.URL, Token: "tok", Format: "go",
		Profiles: []profileFile{{Name: "coverage.out", Data: []byte(goProfileA)}}}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"profile=coverage.out"}; !slices.Equal(*fields, want) {
		t.Errorf("file fields sent = %v, want %v", *fields, want)
	}
}

// Flag parsing stops at the first file, so a flag written behind it is
// refused by name and never opened as a coverage file.
func TestUploadRefusesFlagsAfterTheFiles(t *testing.T) {
	err := run([]string{"upload", "-commit", "abc123", "coverage.out", "-part", "backend"})
	if err == nil || !strings.Contains(err.Error(), "-part comes after a coverage file") {
		t.Errorf("run = %v, want the flag named as misplaced", err)
	}
}

func TestLoadProfiles(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"go.mod":    "module example.com/m\n\ngo 1.22\n",
		"a.out":     goProfileA,
		"b.out":     goProfileB,
		"other.out": goProfileOther,
		"lcov.info": lcovProfile,
		"junk.txt":  "not a coverage report\n",
	})
	in := func(names ...string) []string {
		paths := make([]string, len(names))
		for i, n := range names {
			paths[i] = filepath.Join(dir, n)
		}
		return paths
	}
	goMod := filepath.Join(dir, "go.mod")
	noGit := func(...string) (string, error) { return "", os.ErrNotExist }

	tests := []struct {
		name       string
		paths      []string
		format     string
		pathPrefix string
		wantFiles  []string
		wantFormat string
		wantPrefix string
		wantNotice string // a fragment of what the caller is told; "" for nothing
		wantErr    string
	}{
		{name: "one go profile takes the module as its prefix", paths: in("a.out"),
			wantFiles: []string{"a.out"}, wantFormat: "go", wantPrefix: "example.com/m"},
		{name: "several profiles of the module keep the prefix", paths: in("a.out", "b.out"),
			wantFiles: []string{"a.out", "b.out"}, wantFormat: "go", wantPrefix: "example.com/m"},
		{name: "a profile of another module among them drops the prefix", paths: in("a.out", "other.out"),
			wantFiles: []string{"a.out", "other.out"}, wantFormat: "go", wantNotice: "not all of module example.com/m"},
		// Alone, a file keeps the prefix it always got, whatever it holds.
		{name: "one profile of another module keeps the prefix", paths: in("other.out"),
			wantFiles: []string{"other.out"}, wantFormat: "go", wantPrefix: "example.com/m"},
		{name: "a given prefix is kept as given", paths: in("a.out", "other.out"), pathPrefix: "example.com/x",
			wantFiles: []string{"a.out", "other.out"}, wantFormat: "go", wantPrefix: "example.com/x"},
		{name: "the same file twice counts once", paths: append(in("a.out", "b.out"), filepath.Join(dir, ".", "a.out")),
			wantFiles: []string{"a.out", "b.out"}, wantFormat: "go", wantPrefix: "example.com/m"},
		{name: "files of different formats are refused", paths: in("a.out", "lcov.info"),
			wantErr: "lcov.info is lcov where " + filepath.Join(dir, "a.out") + " is go"},
		{name: "a given format is every file's", paths: in("a.out", "lcov.info"), format: "lcov",
			wantFiles: []string{"a.out", "lcov.info"}, wantFormat: "lcov"},
		{name: "a file of no known format is refused by name", paths: in("a.out", "junk.txt"),
			wantErr: "could not detect the coverage format of " + filepath.Join(dir, "junk.txt")},
		{name: "a missing file is an error", paths: in("a.out", "absent.out"), wantErr: "absent.out"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var notice bytes.Buffer
			files, format, prefix, err := loadProfiles(tt.paths, tt.format, tt.pathPrefix, goMod, noGit, &notice)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, f := range files {
				names = append(names, f.Name)
			}
			if strings.Join(names, ",") != strings.Join(tt.wantFiles, ",") || format != tt.wantFormat || prefix != tt.wantPrefix {
				t.Errorf("got files %v, format %q, prefix %q; want %v, %q, %q", names, format, prefix, tt.wantFiles, tt.wantFormat, tt.wantPrefix)
			}
			if got := notice.String(); (tt.wantNotice == "") != (got == "") || !strings.Contains(got, tt.wantNotice) {
				t.Errorf("notice = %q, want %q", got, tt.wantNotice)
			}
		})
	}
}

func TestPrintResultSaysHowManyFilesWereMerged(t *testing.T) {
	var out bytes.Buffer
	printResult(&out, &uploadResponse{TotalPct: 50, CoveredStmts: 4, TotalStmts: 8, Files: 2, Part: "default", Parts: []string{"default"}})
	if got, want := out.String(), "merged 2 files into one report\nuploaded: 50.0% (4/8 statements)\n"; !strings.HasPrefix(got, want) {
		t.Errorf("printed %q, want it to start with %q", got, want)
	}
	out.Reset()
	printResult(&out, &uploadResponse{TotalPct: 50, CoveredStmts: 4, TotalStmts: 8, Part: "default", Parts: []string{"default"}})
	if strings.Contains(out.String(), "merged") {
		t.Errorf("a single file's result mentions merging: %q", out.String())
	}
}
