package main

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gocov/gocov/internal/readapi"
)

const uploadTestsUsage = "usage: gocov upload-tests [flags] <junit.xml>..."

// testResultsRequest is one test-results upload: the JUnit XML reports
// of a CI step, for a commit's part.
type testResultsRequest struct {
	Server string
	credentials
	Part         string
	Reports      []profileFile
	Uploader     string
	UploaderKind string
	Build        buildInfo
	Meta         metaInfo
}

// testResultsResponse mirrors the server's POST /api/v1/test-results
// response.
type testResultsResponse struct {
	Commit      string `json:"commit"`
	Branch      string `json:"branch"`
	Part        string `json:"part"`
	Cases       int    `json:"cases"`
	Failed      int    `json:"failed"`
	Skipped     int    `json:"skipped"`
	RepoCreated bool   `json:"repo_created"`
}

// runUploadTests is `gocov upload-tests`: it sends a step's JUnit XML
// reports to the server, which keeps them as the commit's test results for
// the part — the repo page lists the slowest. It authenticates and detects
// the build exactly as `gocov upload` does, and like it, a secret-less
// upload that does not land prints why and leaves the build green.
func runUploadTests(args []string, stdout io.Writer) error {
	cmd, err := newUploadCommand("upload-tests", "report file", uploadTestsUsage, "tests (e.g. backend, e2e)")
	if err != nil {
		return err
	}
	paths, err := cmd.parse(args)
	if err != nil {
		return err
	}
	cred, mode, build, err := cmd.resolve()
	if err != nil {
		return err
	}
	_, reports, err := readFiles(paths)
	if err != nil {
		return err
	}

	resp, err := uploadTests(testResultsRequest{
		Server:       *cmd.server,
		credentials:  cred,
		Part:         *cmd.part,
		Reports:      reports,
		Uploader:     "gocov " + version,
		UploaderKind: cmd.cfg.Kind(),
		Build:        build,
		Meta:         detectMeta(osEnv, runGit, build.Commit),
	})
	// A server from before the endpoint answers with its mux's not-found.
	if se, ok := errors.AsType[*serverError](err); ok && se.code == http.StatusNotFound && strings.Contains(se.msg, "page not found") {
		err = errors.New("this server does not take test results (it is older than this CLI): upgrade the server")
	}
	if err != nil {
		if reportSecretLess(mode, "test-results upload", err) {
			return nil
		}
		return err
	}
	printTestResults(stdout, resp)
	return nil
}

func uploadTests(req testResultsRequest) (*testResultsResponse, error) {
	fields := sourceFields(req.Build, req.Meta, req.Part, req.Uploader, req.UploaderKind)
	files := make([]formFile, len(req.Reports))
	for i, r := range req.Reports {
		files[i] = formFile{field: "reports", name: cmp.Or(r.Name, "junit.xml"), data: r.Data}
	}
	body, err := postForm(req.Server, "/api/v1/test-results", req.credentials, fields, files)
	if err != nil {
		return nil, err
	}
	var out testResultsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	return &out, nil
}

// printTestResults writes the upload's outcome to the CI log.
func printTestResults(w io.Writer, resp *testResultsResponse) {
	fmt.Fprintf(w, "uploaded test results for %s: %d %s (%d failed, %d skipped)\n",
		readapi.Short(resp.Commit), resp.Cases, plural(resp.Cases, "case", "cases"), resp.Failed, resp.Skipped)
	if resp.Part != "" && resp.Part != "default" {
		fmt.Fprintf(w, "part: %s\n", resp.Part)
	}
	if resp.RepoCreated {
		fmt.Fprintln(w, "repo registered on first upload")
	}
}
