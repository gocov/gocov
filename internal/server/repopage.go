// The repo page (GET /repos/{slug...}): one repo's current verdict, its
// coverage trend, the files behind its latest commit (every part merged),
// and a paged list of the uploads behind it.

package server

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gocov/gocov/internal/core"
	"github.com/gocov/gocov/internal/store"
)

// handleRepo implements GET /repos/{forge}/{slug...}. The page
// answer is the access decision plus the head tags a crawler reads; the
// numbers behind it come from the UI API's twin of this route, so the
// page itself loads only the repo row the decision needs.
func (s *Server) handleRepo(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := s.reportRepo(w, r)
	if !ok {
		return
	}
	// Only past the access decision may the response name the repo.
	s.serveApp(w, r, http.StatusOK, s.repoPageHead(repo))
}

// buildRepoPage assembles the repo page for the app: the standing of the
// selected branch, the trend behind it and the files of its latest report.
// The upload history pages through its own endpoint (handleAPIRepoUploads), so
// turning a page reads only the uploads. A false second result means the
// answer — a not-found, a refusal or an internal error — is already
// written.
func (s *Server) buildRepoPage(w http.ResponseWriter, r *http.Request) (*repoPageDTO, bool) {
	repo, member, ok := s.reportRepo(w, r)
	if !ok {
		return nil, false
	}

	branch := r.FormValue("branch")

	// The page's reads are independent of each other, so they run side by
	// side: the recent branches (the branch selector), the trend with the
	// files view hanging off its latest report, and the settings button's
	// workspace lookup.
	// The trend follows the page's branch filter, defaulting to the
	// repo's default branch when "All branches" is selected.
	trendBranch := cmp.Or(branch, repo.DefaultBranch)
	var (
		wg           sync.WaitGroup
		branches     []string
		branchesErr  error
		trendReports []*store.CommitReport
		trendErr     error
		latest, base *store.CommitReport
		lastUpload   *store.Upload
		files        *filesViewDTO
		tests        *store.TestSnapshot
	)
	wg.Go(func() {
		branches, branchesErr = s.store.RecentBranches(r.Context(), repo.ID, recentUploads)
	})
	// The slowest tests of the same branch: of its latest commit with test
	// results, which need not be the latest with coverage — CI may upload
	// either alone.
	wg.Go(func() {
		var err error
		if tests, err = s.store.SlowestTests(r.Context(), repo.ID, trendBranch, slowestTestsShown); err != nil && !errors.Is(err, store.ErrNotFound) {
			// An addition to the page rather than its point: left out,
			// not failing the page.
			s.log.Warn("loading slowest tests for repo page", "repo", repo.Slug, "err", err)
		}
	})
	wg.Go(func() {
		trendReports, trendErr = s.store.ListBranchCommitReports(r.Context(), repo.ID, trendBranch, trendReportLimit)
		if trendErr != nil {
			return
		}
		// The verdict, stats and files view all describe the selected
		// branch's current standing (the default branch when "All
		// branches" is chosen); they ride inside the branch-filtered region
		// so the selector moves them together with the trend and history.
		// trendReports come newest first, so they carry the latest report;
		// it is measured against the same baseline as its commit's merged
		// upload page and source views (core.CommitBaseline).
		if len(trendReports) == 0 {
			return
		}
		latest = trendReports[0]
		base = core.CommitBaseline(r.Context(), s.store, repo, latest)
		var err error
		if files, lastUpload, err = s.loadCommitFilesView(r.Context(), repo, latest, base); err != nil {
			s.log.Warn("loading files for repo page", "commit", latest.CommitSHA, "err", err)
		}
	})
	wg.Wait()

	if branchesErr != nil {
		s.internalError(w, "listing recent branches", branchesErr)
		return nil, false
	}
	if trendErr != nil {
		s.internalError(w, "listing reports for trend", trendErr)
		return nil, false
	}

	dto := &repoPageDTO{
		Repo: repoHeadDTO{
			repoRefDTO:    newRepoRefDTO(repo),
			DefaultBranch: repo.DefaultBranch,
			Gate:          newGateDTO(repo.Gate),
			// The settings page is a signed-in member's (signedIn): anyone
			// admitted through the public branch, and everyone on an open
			// instance, would follow the button to a 404. With sign-in on,
			// membership already is a tracked workspace owning the repo.
			CanSettings: member && s.authEnabled(),
		},
		Branches:    branches,
		TrendBranch: trendBranch,
		Trend:       []trendPointDTO{},
		Tests:       newTestsDTO(tests),
	}
	if dto.Branches == nil {
		dto.Branches = []string{}
	}
	// The trend reads oldest first. It is the branch's history as the store
	// keeps it — the default branch's without PR builds, a feature branch's
	// with its PR's builds — the same reports the summary above describes.
	for _, report := range slices.Backward(trendReports) {
		dto.Trend = append(dto.Trend, trendPointDTO{
			UploadID:   report.UploadID,
			SHA:        report.CommitSHA,
			Coverage:   report.TotalPct,
			At:         report.CreatedAt,
			GateFailed: report.GateFailed,
		})
	}
	if latest == nil {
		return dto, true
	}

	summary := &repoSummaryDTO{
		Verdict: gateVerdict("The latest commit", latest.TotalPct, latest.DiffCoverage, latest.GateFailed, store.JudgedGate(latest.Gate, repo.Gate), latest.GateBasePct),
		Commit: repoCommitDTO{
			UploadID:  latest.UploadID,
			SHA:       latest.CommitSHA,
			At:        latest.CreatedAt,
			Branch:    latest.Branch,
			PRID:      latest.PRID,
			IsDefault: latest.Branch == repo.DefaultBranch,
		},
		CoveredStmts: latest.CoveredStmts,
		TotalStmts:   latest.TotalStmts,
	}
	if base != nil {
		summary.Verdict.against(base.UploadID, base.CommitSHA, base.TotalPct)
	}
	if lastUpload != nil {
		summary.LastUpload = &lastUploadDTO{At: lastUpload.CreatedAt, CIProvider: lastUpload.Meta.CIProvider}
	}
	dto.Files = files
	dto.Summary = summary
	return dto, true
}

// loadCommitFilesView builds the repo page's files card from the latest
// commit's merged report: the files of every part's latest upload (and of
// the parts it carried forward), merged
// the way the recompute merged the totals (core.MergeParts), against the
// baseline commit's parts merged the same way. A commit uploaded in parts
// (backend, frontend) lists every part's files, not only the last part in.
// It also returns the commit's latest upload, the newest of the parts it
// read — not always the report's own (UploadID), which for a commit the
// default branch keeps is that branch's build (core.Pipeline.Recompute).
func (s *Server) loadCommitFilesView(ctx context.Context, repo *store.Repo, latest, base *store.CommitReport) (*filesViewDTO, *store.Upload, error) {
	var (
		wg        sync.WaitGroup
		uploads   map[int64]*store.Upload
		files     []*store.UploadFile
		err       error
		baseFiles map[string]*store.UploadFile
	)
	wg.Go(func() { uploads, files, err = s.commitFiles(ctx, repo.ID, latest.CommitSHA) })
	if base != nil {
		// The comparison is decoration, never worth failing the card over.
		wg.Go(func() {
			_, bf, berr := s.commitFiles(ctx, repo.ID, base.CommitSHA)
			if berr != nil {
				s.log.Warn("loading baseline files for repo page", "commit", base.CommitSHA, "err", berr)
				return
			}
			baseFiles = filesByPath(bf)
		})
	}
	wg.Wait()
	if err != nil {
		return nil, nil, err
	}
	view := buildFilesView(latest.DiffCoverage, uploads, files, baseFiles)
	view.Merged = true
	// The commit's own: a part it carried forward is another commit's
	// upload, and can even be newer than the commit's.
	var last *store.Upload
	for _, u := range uploads {
		if u.CommitSHA == latest.CommitSHA && (last == nil || u.ID > last.ID) {
			last = u
		}
	}
	return view, last, nil
}

// commitFiles reads a commit's merged files: the uploads its report is
// built from (the latest of each of its parts, and those it carried
// forward), keyed by id, and their files merged (core.MergeParts).
func (s *Server) commitFiles(ctx context.Context, repoID int64, commitSHA string) (map[int64]*store.Upload, []*store.UploadFile, error) {
	parts, err := s.store.ReportUploads(ctx, repoID, commitSHA)
	if err != nil {
		return nil, nil, err
	}
	uploads := make(map[int64]*store.Upload, len(parts))
	ids := make([]int64, len(parts))
	for i, p := range parts {
		uploads[p.ID] = p
		ids[i] = p.ID
	}
	files, err := s.store.PartFiles(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	return uploads, core.MergeParts(files), nil
}

// commitFile reads one file of a commit merged across its parts — the
// source view's read behind a merged files card, which needs a single
// file of parts that may carry thousands. store.ErrNotFound when no part
// reports the path.
func (s *Server) commitFile(ctx context.Context, repoID int64, commitSHA, path string) (*store.UploadFile, error) {
	parts, err := s.store.ReportUploads(ctx, repoID, commitSHA)
	if err != nil {
		return nil, err
	}
	var found []*store.UploadFile
	for _, p := range parts {
		f, err := s.store.UploadFile(ctx, p.ID, path)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		found = append(found, f)
	}
	if len(found) == 0 {
		return nil, store.ErrNotFound
	}
	return core.MergeParts(found)[0], nil
}

// repoPageDTO is the repo page for the app. The trend arrives as raw
// points and the files as a flat list: the chart's geometry and the
// directory tree are the client's to build.
type repoPageDTO struct {
	Repo        repoHeadDTO     `json:"repo"`
	Branches    []string        `json:"branches"`
	TrendBranch string          `json:"trend_branch"`
	Summary     *repoSummaryDTO `json:"summary"`
	Trend       []trendPointDTO `json:"trend"`
	Files       *filesViewDTO   `json:"files"`
	Tests       *testsDTO       `json:"tests"`
}

type repoHeadDTO struct {
	repoRefDTO
	DefaultBranch string  `json:"default_branch"`
	Gate          gateDTO `json:"gate"`
	// CanSettings is the settings button: signed-in members of a tracked
	// workspace.
	CanSettings bool `json:"can_settings"`
}

// repoSummaryDTO is the branch's current standing; nil until the branch
// has a report.
type repoSummaryDTO struct {
	Verdict      verdictDTO     `json:"verdict"`
	Commit       repoCommitDTO  `json:"commit"`
	CoveredStmts int64          `json:"covered_stmts"`
	TotalStmts   int64          `json:"total_stmts"`
	LastUpload   *lastUploadDTO `json:"last_upload"`
}

type repoCommitDTO struct {
	UploadID  int64     `json:"upload_id"`
	SHA       string    `json:"sha"`
	At        time.Time `json:"at"`
	Branch    string    `json:"branch"`
	PRID      string    `json:"pr_id"`
	IsDefault bool      `json:"is_default"`
}

type lastUploadDTO struct {
	At         time.Time `json:"at"`
	CIProvider string    `json:"ci_provider"` // "github", "gitlab", "bitbucket", "circleci"; "" when unknown
}

// trendPointDTO is one point of the coverage trend, oldest first.
type trendPointDTO struct {
	UploadID   int64     `json:"upload_id"`
	SHA        string    `json:"sha"`
	Coverage   float64   `json:"coverage"`
	At         time.Time `json:"at"`
	GateFailed bool      `json:"gate_failed"`
}

// testsDTO is the test results of the branch's latest tested commit: its
// totals, every part together, and its slowest cases; nil when the branch
// has none.
type testsDTO struct {
	SHA     string        `json:"sha"`
	At      time.Time     `json:"at"` // the commit's latest test-results upload
	Parts   int           `json:"parts"`
	Total   int           `json:"total"`
	Failed  int           `json:"failed"`
	Skipped int           `json:"skipped"`
	Slowest []testCaseDTO `json:"slowest"`
}

type testCaseDTO struct {
	Suite      string  `json:"suite"`
	Name       string  `json:"name"`
	DurationMS float64 `json:"duration_ms"`
	Outcome    string  `json:"outcome"` // passed / failed / skipped
}

func newTestsDTO(snap *store.TestSnapshot) *testsDTO {
	if snap == nil {
		return nil
	}
	dto := &testsDTO{
		SHA:     snap.CommitSHA,
		At:      snap.UploadedAt,
		Parts:   snap.Parts,
		Total:   snap.Total,
		Failed:  snap.Failed,
		Skipped: snap.Skipped,
		Slowest: make([]testCaseDTO, len(snap.Slowest)),
	}
	for i, c := range snap.Slowest {
		dto.Slowest[i] = testCaseDTO{
			Suite:      c.Suite,
			Name:       c.Name,
			DurationMS: float64(c.Duration.Microseconds()) / 1000,
			Outcome:    string(c.Outcome),
		}
	}
	return dto
}

// uploadRowDTO is one row of the upload history.
type uploadRowDTO struct {
	ID       int64     `json:"id"`
	SHA      string    `json:"sha"`
	Branch   string    `json:"branch"`
	PRID     string    `json:"pr_id"`
	Coverage float64   `json:"coverage"`
	Gate     string    `json:"gate"` // pass / fail / none, against the gate it was judged by
	At       time.Time `json:"at"`
}

// handleAPIRepo implements GET /api/ui/repos/{forge}/{slug...}, the repo
// page's data. Like the page it may be read anonymously on a public repo.
func (s *Server) handleAPIRepo(w http.ResponseWriter, r *http.Request) {
	if dto, ok := s.buildRepoPage(w, r); ok {
		s.writeJSON(w, dto)
	}
}

// repoUploadsDTO is one page of the repo page's upload history.
type repoUploadsDTO struct {
	Uploads  []uploadRowDTO `json:"uploads"`
	HasOlder bool           `json:"has_older"`
}

// handleAPIRepoUploads implements GET
// /api/ui/repo-uploads/{forge}/{slug...}?branch=&page=, the repo page's
// upload history. It answers to the same access decision as the page.
func (s *Server) handleAPIRepoUploads(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := s.reportRepo(w, r)
	if !ok {
		return
	}
	branch := r.FormValue("branch")

	// Fetch the page and one row beyond it, so "Older" knows whether to
	// render.
	offset, limit := uploadsPage(r.FormValue("page"))*uploadsPageSize, uploadsPageSize+1
	var (
		fetched []*store.Upload
		err     error
	)
	if branch == "" {
		fetched, err = s.store.ListUploads(r.Context(), repo.ID, offset, limit)
	} else {
		fetched, err = s.store.ListBranchUploads(r.Context(), repo.ID, branch, offset, limit)
	}
	if err != nil {
		s.internalError(w, "listing uploads", err)
		return
	}
	shown := fetched[:min(len(fetched), uploadsPageSize)]
	dto := &repoUploadsDTO{
		Uploads:  make([]uploadRowDTO, 0, len(shown)),
		HasOlder: len(fetched) > uploadsPageSize,
	}
	for _, u := range shown {
		dto.Uploads = append(dto.Uploads, uploadRowDTO{
			ID:       u.ID,
			SHA:      u.CommitSHA,
			Branch:   u.Branch,
			PRID:     u.PRID,
			Coverage: u.TotalPct,
			Gate:     gateState(store.JudgedGate(u.Gate, repo.Gate), u.GateFailed),
			At:       u.CreatedAt,
		})
	}
	s.writeJSON(w, dto)
}

// uploadsPage reads the upload history's ?page=, a page number counted
// from zero. A value that is not one (absent, not a number, below zero)
// is the first page. A number past the last page is an empty page however
// large it is: strconv.Atoi answers one too large for an int with the
// largest int, and the page is capped at maxUploadsPage, so its offset
// cannot wrap into a negative one, which the store refuses, or into
// another page's.
func uploadsPage(raw string) int {
	page, _ := strconv.Atoi(raw)
	return min(max(page, 0), maxUploadsPage)
}

const (
	uploadsPageSize = 10
	// maxUploadsPage is the last page whose offset is still an int.
	maxUploadsPage = math.MaxInt / uploadsPageSize
	// recentUploads bounds the newest-uploads fetch that fills the branch
	// selector.
	recentUploads = 100
	// trendReportLimit bounds the branch history behind the coverage trend
	// and the dashboard's sparklines.
	trendReportLimit = 60
	// slowestTestsShown is how many of the latest tested commit's slowest
	// tests the repo page lists.
	slowestTestsShown = 20
)
