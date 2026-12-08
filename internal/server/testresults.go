// The test-results endpoint: a CI job posts its JUnit XML reports here,
// beside (not inside) its coverage upload. It takes the coverage upload's
// credentials, fields and limits, and hands the reports to the pipeline
// (core.Pipeline.AcceptTests), which stores them as the part's results for
// the commit; the repo page shows the slowest of them.

package server

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/gocov/gocov/internal/core"
	"github.com/gocov/gocov/internal/store"
)

// maxTestReportsPerUpload caps how many report files one test-results
// upload may carry. Some runners write one file per test class (Maven
// Surefire's TEST-*.xml), so the cap is generous; it stays well under the
// thousand parts Go reads from one multipart form.
const maxTestReportsPerUpload = 500

type testResultsResponse struct {
	Commit      string `json:"commit"`
	Branch      string `json:"branch"` // as stored: a commit the default branch built stays there
	Part        string `json:"part"`
	Cases       int    `json:"cases"`
	Failed      int    `json:"failed"`
	Skipped     int    `json:"skipped"`
	RepoCreated bool   `json:"repo_created,omitzero"`
}

// handleTestResults is POST /api/v1/test-results. Multipart form: repeated
// file field "reports", one JUnit XML file each; value fields repo, commit
// (required), branch, pr_id and part, as for an upload, and the same
// credentials — a bearer token, an OIDC identity token or a fork PR's
// workflow run. The results replace the part's earlier ones for the commit.
func (s *Server) handleTestResults(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	// Not every ResponseWriter supports deadlines (test recorders do not);
	// the read is still capped by maxUploadBytes either way.
	_ = http.NewResponseController(w).SetReadDeadline(start.Add(uploadReadTimeout))
	auth, ok := s.authenticateUpload(w, r)
	if !ok {
		return
	}
	target, ok := s.readUploadTarget(w, r, auth)
	if !ok {
		return
	}
	// The parts cap of coverage (maxPartsPerCommit), for the same reason: a
	// part name that varies by job (-part $CI_JOB_ID) would add a run with
	// every job, and the repo page reads each one. Re-uploading a part the
	// commit has is always allowed — it replaces. Checked before the reports
	// are read, so an upload over the cap costs no parse.
	if parts, err := s.store.CommitTestParts(r.Context(), target.repo.ID, target.commit); err != nil {
		s.internalError(w, "counting commit test parts", err)
		return
	} else if len(parts) >= maxPartsPerCommit && !slices.Contains(parts, target.part) {
		httpError(w, http.StatusBadRequest, "commit %s already has test results for %d parts (the maximum); check that the upload's part name is stable across CI jobs", target.commit, len(parts))
		return
	}
	reports, ok := readTestReports(w, r)
	if !ok {
		return
	}
	// Test results keep no provenance; the CI service is what the pipeline
	// reads (core.buildPR), which a tokenless upload has set for it.
	meta := buildUploadMeta(r, nil, 0, 0)
	if !s.claimTokenless(w, r, auth, target, store.ClaimTests, &meta) {
		return
	}
	run, err := s.pipeline.AcceptTests(r.Context(), core.TestSubmission{
		Repo:       target.repo,
		Commit:     target.commit,
		Branch:     target.branch,
		PRID:       target.prID,
		Part:       target.part,
		Reports:    reports,
		CIProvider: meta.CIProvider,
	})
	if err != nil {
		s.releaseTokenless(r, auth, target, store.ClaimTests)
		_, badReport := errors.AsType[*core.TestReportError](err)
		switch {
		case errors.Is(err, core.ErrTooManyTestCases):
			httpError(w, http.StatusRequestEntityTooLarge, "%v", err)
		case badReport, errors.Is(err, core.ErrNoTestCases):
			httpError(w, http.StatusUnprocessableEntity, "%v", err)
		default:
			s.internalError(w, "accepting test results", err)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.MarshalWrite(w, testResultsResponse{
		Commit:      run.CommitSHA,
		Branch:      run.Branch,
		Part:        run.Part,
		Cases:       run.Cases,
		Failed:      run.Failed,
		Skipped:     run.Skipped,
		RepoCreated: target.repoCreated,
	})
}

// readTestReports reads the request's report files, writing the error
// response itself.
func readTestReports(w http.ResponseWriter, r *http.Request) ([]core.TestReport, bool) {
	headers := r.MultipartForm.File["reports"]
	switch {
	case len(headers) == 0:
		httpError(w, http.StatusBadRequest, "missing file field: reports")
		return nil, false
	case len(headers) > maxTestReportsPerUpload:
		httpError(w, http.StatusBadRequest, "an upload takes up to %d test reports, and this one has %d: split them across parts", maxTestReportsPerUpload, len(headers))
		return nil, false
	}
	reports := make([]core.TestReport, 0, len(headers))
	for _, h := range headers {
		data, err := readFormFile(h)
		if err != nil {
			httpError(w, http.StatusBadRequest, "reading test report: %v", err)
			return nil, false
		}
		reports = append(reports, core.TestReport{Name: baseName(h.Filename), Data: data})
	}
	return reports, true
}
