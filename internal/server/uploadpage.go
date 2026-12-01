// The upload page (GET /uploads/{id}): what one upload actually reported
// — its verdict against the repo's gate, per-file coverage with the lines
// left uncovered, what changed against the previous upload, and where the
// upload came from. GET /uploads/{id}/profile hands back the raw profile
// it was built from.

package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gocov/gocov/internal/core"
	"github.com/gocov/gocov/internal/diffcov"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

// handleUploadPage implements GET /uploads/{id}. Like the repo page it
// answers with the access decision and the head tags; the report itself
// is the UI API's to assemble.
func (s *Server) handleUploadPage(w http.ResponseWriter, r *http.Request) {
	upload, repo, ok := s.reportUpload(w, r)
	if !ok {
		return
	}
	s.serveApp(w, r, http.StatusOK, uploadPageHead(repo, upload))
}

// buildUploadPage assembles the upload page for the app: its verdict
// against the repo's gate, the files it moved against the baseline, and
// where it came from. A false second result means the answer is already
// written.
//
// ?parts=merged shows the upload's commit with every part merged instead —
// the numbers the forge surfaces state for a commit uploaded in parts, and
// what they link to (core's ReportURL): the commit's merged report, and
// the files of every part merged the way the repo page's files card merges
// them, against the commit's baseline (core.CommitBaseline). The Upload
// card still describes the upload the page is named for. A commit of one
// part, or without a merged report yet, reads as the upload alone. A PR
// build of a commit the default branch keeps reads the merged report as
// its own build stated it (core.MergedReportFor).
func (s *Server) buildUploadPage(w http.ResponseWriter, r *http.Request) (*uploadPageDTO, bool) {
	u, repo, ok := s.reportUpload(w, r)
	if !ok {
		return nil, false
	}

	// The baseline is the newest earlier gate-passing upload on the same
	// branch; its per-file coverage feeds the before → after column, and its
	// total feeds the headline delta — the same baseline the source view
	// uses.
	shown := pageReport{"This upload", u.TotalPct, u.CoveredStmts, u.TotalStmts, u.DiffCoverage, u.GateFailed, u.Gate, u.GateBasePct}
	loadFiles := func(ctx context.Context) (*filesViewDTO, *baseRefDTO, error) {
		files, base, err := s.loadFilesView(ctx, repo, u)
		if base == nil {
			return files, nil, err
		}
		return files, &baseRefDTO{UploadID: base.ID, SHA: base.CommitSHA, Coverage: base.TotalPct}, err
	}
	if r.FormValue("parts") == "merged" {
		cr, err := s.store.CommitReport(r.Context(), repo.ID, u.CommitSHA)
		switch {
		case err == nil && cr.PartCount > 1:
			if cr, err = core.MergedReportFor(r.Context(), s.store, repo, cr, u); err != nil {
				s.internalError(w, "loading commit parts", err)
				return nil, false
			}
			shown = pageReport{"This commit", cr.TotalPct, cr.CoveredStmts, cr.TotalStmts, cr.DiffCoverage, cr.GateFailed, cr.Gate, cr.GateBasePct}
			loadFiles = func(ctx context.Context) (*filesViewDTO, *baseRefDTO, error) {
				base := core.CommitBaseline(ctx, s.store, repo, cr)
				files, _, err := s.loadCommitFilesView(ctx, repo, cr, base)
				if base == nil {
					return files, nil, err
				}
				return files, &baseRefDTO{UploadID: base.UploadID, SHA: base.CommitSHA, Coverage: base.TotalPct}, err
			}
		case err != nil && !errors.Is(err, store.ErrNotFound):
			s.internalError(w, "loading commit report", err)
			return nil, false
		}
	}

	// The files and the provenance card read independently.
	var (
		wg         sync.WaitGroup
		files      *filesViewDTO
		base       *baseRefDTO
		err        error
		provenance provenanceDTO
	)
	wg.Go(func() { files, base, err = loadFiles(r.Context()) })
	wg.Go(func() { provenance = s.uploadProvenance(r.Context(), u) })
	wg.Wait()
	if err != nil {
		s.internalError(w, "loading upload files", err)
		return nil, false
	}
	dto := &uploadPageDTO{
		Repo:         newRepoRefDTO(repo),
		Upload:       newUploadHeadDTO(u),
		Verdict:      gateVerdict(shown.subject, shown.pct, shown.diff, shown.gateFailed, store.JudgedGate(shown.gate, repo.Gate), shown.gateBasePct),
		CoveredStmts: shown.coveredStmts,
		TotalStmts:   shown.totalStmts,
		Diff:         newDiffCovDTO(shown.diff),
		Files:        files,
		Provenance:   provenance,
	}
	if base != nil {
		dto.Verdict.against(base.UploadID, base.SHA, base.Coverage)
	}
	if u.RawBlobKey != "" {
		dto.DownloadURL = new(uploadProfileURL(u))
	}
	return dto, true
}

// pageReport is the report an upload page states: the upload's own, or
// its commit's merged across parts. subject names it in the verdict.
type pageReport struct {
	subject                  string
	pct                      float64
	coveredStmts, totalStmts int64
	diff                     *diffcov.Result
	gateFailed               bool
	gate                     *store.Gate
	gateBasePct              *float64
}

// uploadProfileURL is the raw-profile download route for an upload.
func uploadProfileURL(u *store.Upload) string {
	return fmt.Sprintf("/uploads/%d/profile", u.ID)
}

// uploadPageDTO is the upload page for the app.
type uploadPageDTO struct {
	Repo         repoRefDTO    `json:"repo"`
	Upload       uploadHeadDTO `json:"upload"`
	Verdict      verdictDTO    `json:"verdict"`
	CoveredStmts int64         `json:"covered_stmts"`
	TotalStmts   int64         `json:"total_stmts"`
	Diff         *diffCovDTO   `json:"diff"`
	Files        *filesViewDTO `json:"files"`
	Provenance   provenanceDTO `json:"provenance"`
	// DownloadURL is the raw profile's route, null when the upload kept no
	// profile to hand back.
	DownloadURL *string `json:"download_url"`
}

type uploadHeadDTO struct {
	ID            int64     `json:"id"`
	SHA           string    `json:"sha"`
	Branch        string    `json:"branch"`
	PRID          string    `json:"pr_id"`
	At            time.Time `json:"at"`
	CommitMessage string    `json:"commit_message"`
	CommitAuthor  string    `json:"commit_author"`
	Tokenless     bool      `json:"tokenless"`
}

// diffCovDTO is the PR diff's coverage; absent for uploads whose diff
// could not be fetched (or that are not PR builds at all).
type diffCovDTO struct {
	Coverage       float64 `json:"coverage"`
	CoveredLines   int64   `json:"covered_lines"`
	TotalLines     int64   `json:"total_lines"`
	ChangedFiles   int     `json:"changed_files"`
	UnmatchedFiles int     `json:"unmatched_files"`
}

func newUploadHeadDTO(u *store.Upload) uploadHeadDTO {
	return uploadHeadDTO{
		ID:            u.ID,
		SHA:           u.CommitSHA,
		Branch:        u.Branch,
		PRID:          u.PRID,
		At:            u.CreatedAt,
		CommitMessage: u.Meta.CommitMessage,
		CommitAuthor:  u.Meta.CommitAuthor,
		Tokenless:     u.Meta.Tokenless,
	}
}

// newDiffCovDTO is nil for a report without diff coverage.
func newDiffCovDTO(dc *diffcov.Result) *diffCovDTO {
	if dc == nil {
		return nil
	}
	return &diffCovDTO{
		Coverage:       dc.Percent(),
		CoveredLines:   dc.CoveredLines,
		TotalLines:     dc.TotalLines,
		ChangedFiles:   len(dc.Files),
		UnmatchedFiles: len(dc.UnmatchedFiles),
	}
}

// provenanceDTO is the Upload card: what we recorded about how this upload
// arrived. Every field degrades to empty for uploads made before the
// metadata was captured or through the raw API.
// The card's sentences are the app's to write (web/src/lib/format.ts): it
// is sent the facts, as numbers and codes.
type provenanceDTO struct {
	ReceivedAt   time.Time `json:"received_at"`
	ProfileName  string    `json:"profile_name"`
	ProfileBytes int64     `json:"profile_bytes"` // 0 when not recorded
	Format       string    `json:"format"`
	CIProvider   string    `json:"ci_provider"` // "github", "gitlab", "bitbucket", "circleci"; "" when unknown
	CIRunURL     string    `json:"ci_run_url"`
	Uploader     string    `json:"uploader"`
	UploaderKind string    `json:"uploader_kind"` // "cli", "action"; "" when unknown
	Part         string    `json:"part"`          // the upload's part, "" for the default single profile
	Parts        int       `json:"parts"`         // parts merged into the commit's report; 0 when unknown
	ProcessMs    int64     `json:"process_ms"`    // server processing time; 0 when not recorded
	IgnoredFiles int       `json:"ignored_files"` // files the ignore patterns dropped
	// Carried are the parts among Parts the commit's report took from
	// earlier commits; empty when none.
	Carried []carriedPartDTO `json:"carried"`
}

// handleAPIUpload implements GET /api/ui/uploads/{id}.
func (s *Server) handleAPIUpload(w http.ResponseWriter, r *http.Request) {
	if dto, ok := s.buildUploadPage(w, r); ok {
		s.writeJSON(w, dto)
	}
}

// loadFilesView reads an upload's files and, side by side, the baseline
// they are measured against (baselineUpload), and builds the files card
// from both — shared by the upload page and the repo page. base is the
// baseline upload, nil when there is none. An upload without per-file data
// yields an empty card, not an error.
func (s *Server) loadFilesView(ctx context.Context, repo *store.Repo, upload *store.Upload) (view *filesViewDTO, base *store.Upload, err error) {
	var (
		wg        sync.WaitGroup
		files     []*store.UploadFile
		baseFiles map[string]*store.UploadFile
	)
	wg.Go(func() { base, baseFiles = s.baselineUpload(ctx, repo, upload) })
	wg.Go(func() { files, err = s.store.UploadFiles(ctx, upload.ID) })
	wg.Wait()
	if err != nil {
		return nil, nil, err
	}
	return buildFilesView(upload.DiffCoverage, map[int64]*store.Upload{upload.ID: upload}, files, baseFiles), base, nil
}

// buildFilesView pairs each file with its coverage at the baseline — the
// files card. The files come from the uploads keyed by id (one upload, or
// every part of a commit), each row linking to the upload it came from;
// diff marks the files whose source the PR touched, and a nil baseFiles
// means there is no baseline. The directory tree the card draws is the
// client's to build from these rows.
func buildFilesView(diff *diffcov.Result, uploads map[int64]*store.Upload, files []*store.UploadFile, baseFiles map[string]*store.UploadFile) *filesViewDTO {
	hasBase := baseFiles != nil
	var diffPaths []string
	if diff != nil {
		for _, df := range diff.Files {
			diffPaths = append(diffPaths, df.Path)
		}
		diffPaths = append(diffPaths, diff.UnmatchedFiles...)
	}
	touched := diffcov.NewDiffPaths(diffPaths)

	// Each row keeps its delta and whether it changed at all, which order
	// the card but are not sent.
	type sortedRow struct {
		fileRowDTO
		delta   float64
		changed bool
	}
	rows := make([]sortedRow, 0, len(files))
	for _, f := range files {
		missed := diffcov.MissedSpans(f.Blocks)
		row := sortedRow{
			UploadID:     f.UploadID,
			Path:         f.Path,
			Coverage:     f.Pct,
			CoveredStmts: f.CoveredStmts,
			TotalStmts:   f.TotalStmts,
			Uncovered:    formatRanges(missed),
		}
		if hasBase {
			if bf, ok := baseFiles[f.Path]; ok {
				row.Before = new(bf.Pct)
				row.BeforeCoveredStmts = new(bf.CoveredStmts)
				row.BeforeTotalStmts = new(bf.TotalStmts)
				row.delta = f.Pct - bf.Pct
				// A move too small to show as a percentage is not a change.
				if coverageMoved(row.delta) {
					row.CoverageChanged = true
				}
				// Lines that ran at the baseline and miss now are a change
				// even when the percentage holds; a file missing nothing
				// needs no look at the baseline's blocks.
				if !row.CoverageChanged && len(missed) > 0 && len(regressedFrom(missed, bf.Blocks)) > 0 {
					row.CoverageChanged = true
				}
			} else {
				row.NewFile = true
				row.CoverageChanged = true
			}
		}
		var prefix string
		if u := uploads[f.UploadID]; u != nil {
			prefix = u.PathPrefix
		}
		row.SourceChanged = touched.Touches(f.Path, prefix)
		row.changed = row.CoverageChanged || row.SourceChanged
		rows = append(rows, row)
	}

	if hasBase {
		slices.SortStableFunc(rows, func(a, b sortedRow) int {
			if a.changed != b.changed {
				if a.changed {
					return -1
				}
				return 1
			}
			if a.changed {
				if c := cmp.Compare(a.delta, b.delta); c != 0 {
					return c
				}
			}
			return cmp.Compare(a.Path, b.Path)
		})
	}

	dto := &filesViewDTO{HasBase: hasBase, Files: make([]fileRowDTO, len(rows))}
	for i, row := range rows {
		dto.Files[i] = row.fileRowDTO
	}
	return dto
}

// coverageMoved reports whether a coverage delta is one the UI shows as a
// move — the app's trend() draws the same line (web/src/lib/format.ts;
// testdata/presentation.json pins the two).
func coverageMoved(delta float64) bool { return delta >= deltaEpsilon || delta <= -deltaEpsilon }

// deltaEpsilon is the smallest coverage move the UI shows as one: below
// it a file reads as unchanged rather than as a rounded-away "+0.0%".
const deltaEpsilon = 0.05

// gateState is a judged gate's outcome in one word: none when no rule
// was set, otherwise pass or fail.
func gateState(g store.Gate, failed bool) string {
	switch {
	case !g.Configured():
		return "none"
	case failed:
		return "fail"
	}
	return "pass"
}

// gateVerdict states a coverage standing against the gate it was judged
// by (store.JudgedGate), once at the top of the upload page (for that
// upload) and of the repo page (for the branch's newest merged report).
// The headline pass/fail follows the stored gate result; the reason
// narrates each rule against the values measured, so a reader sees why it
// stands. dropBase is the drop baseline the gate was judged against
// (GateBasePct), so the reason narrates the comparison the gate made
// rather than the page's own baseline; subject is how the reason names
// what was measured ("This upload").
func gateVerdict(subject string, totalPct float64, diff *diffcov.Result, gateFailed bool, gate store.Gate, dropBase *float64) verdictDTO {
	v := verdictDTO{State: gateState(gate, gateFailed), Coverage: totalPct}
	if v.State == "none" {
		v.State = "neutral" // the verdict card's word for it
	}
	v.Reason = core.GateReason(totalPct, diff, gate, dropBase, subject)
	return v
}

// uploadProvenance builds the Upload card from the upload's captured metadata,
// resolving how many parts merged into the commit for the flags line.
func (s *Server) uploadProvenance(ctx context.Context, u *store.Upload) provenanceDTO {
	m := u.Meta
	p := provenanceDTO{
		ReceivedAt:   u.CreatedAt,
		ProfileName:  cmp.Or(m.ProfileName, profileFilename(u.Format)),
		ProfileBytes: m.ProfileBytes,
		Format:       u.Format,
		CIProvider:   m.CIProvider,
		CIRunURL:     m.CIRunURL,
		Uploader:     m.Uploader,
		UploaderKind: m.UploaderKind,
		ProcessMs:    m.ProcessMillis,
		IgnoredFiles: m.IgnoredFiles,
		Carried:      []carriedPartDTO{},
	}
	if u.Part != "" && u.Part != core.DefaultPart {
		p.Part = u.Part
	}
	// Count the parts that fed the commit for the flags line, naming those
	// it carried forward.
	if parts, err := s.store.ReportUploads(ctx, u.RepoID, u.CommitSHA); err == nil {
		p.Parts = len(parts)
		p.Carried = newCarriedPartDTOs(core.CarriedParts(u.CommitSHA, parts))
	}
	return p
}

// maxUncoveredRanges caps the ranges shown per file in the table.
const maxUncoveredRanges = 6

// uncoveredRanges formats the ranges of executable lines nothing ran over
// (diffcov.MissedSpans), e.g. "45-52, 88 +3 more".
func uncoveredRanges(blocks []profile.Block) string {
	return formatRanges(diffcov.MissedSpans(blocks))
}

// formatRanges is uncoveredRanges for spans already merged.
func formatRanges(merged []diffcov.Span) string {
	if len(merged) == 0 {
		return ""
	}

	var parts []string
	for i, sp := range merged {
		if i == maxUncoveredRanges {
			parts = append(parts, fmt.Sprintf("+%d more", len(merged)-maxUncoveredRanges))
			break
		}
		parts = append(parts, sp.String())
	}
	return strings.Join(parts, ", ")
}

// lineCounts maps each line a statement block spans, from line 1 up to at
// most limit, to the highest count of such a block over it: a key means
// the line is executable, a positive value that it ran — diffcov's line
// rule, line by line. The source view overlays this.
// limit is the length of a file whose content is at hand: block ranges
// come from uploaders and may claim millions of lines, so there is no
// unbounded mode — code without a file length works on merged spans
// instead (diffcov.MergedSpans).
func lineCounts(blocks []profile.Block, limit int) map[int]int {
	counts := map[int]int{}
	for _, b := range blocks {
		if !diffcov.Statement(b) {
			continue
		}
		for l := max(b.StartLine, 1); l <= min(b.EndLine, limit); l++ {
			counts[l] = max(counts[l], b.Count)
		}
	}
	return counts
}

// regressedSpans returns the lines a file executes-but-misses now that were
// hit at the baseline, matched by line number — best effort without a
// line-level diff. Spans rather than lines, because uploader-declared
// blocks may claim millions of lines.
func regressedSpans(cur, base []profile.Block) []diffcov.Span {
	return regressedFrom(diffcov.MissedSpans(cur), base)
}

// regressedFrom is regressedSpans for the file's missed spans already
// merged (diffcov.MissedSpans).
func regressedFrom(missed []diffcov.Span, base []profile.Block) []diffcov.Span {
	return diffcov.IntersectSpans(missed, diffcov.MergedSpans(base, diffcov.Ran))
}

// handleUploadProfile implements GET /uploads/{id}/profile — the raw coverage
// profile the upload was built from, served as an attachment; a zip of them
// when the upload carried several. Same visibility rule as the upload page.
func (s *Server) handleUploadProfile(w http.ResponseWriter, r *http.Request) {
	upload, _, ok := s.reportUpload(w, r)
	if !ok {
		return
	}
	if upload.RawBlobKey == "" {
		http.NotFound(w, r)
		return
	}
	raw, err := s.blobs.Get(r.Context(), upload.RawBlobKey)
	if err != nil {
		s.internalError(w, "loading raw profile", err)
		return
	}
	name := fmt.Sprintf("%s-%s", core.ShortSHA(upload.CommitSHA), profileFilename(upload.Format))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if upload.Meta.ProfileCount > 1 {
		// An upload of several files kept them as an archive.
		name = fmt.Sprintf("%s-profiles.zip", core.ShortSHA(upload.CommitSHA))
		w.Header().Set("Content-Type", "application/zip")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	if _, err := w.Write(raw); err != nil {
		s.log.Warn("writing raw profile", "upload", upload.ID, "err", err)
	}
}

// profileFilename is the conventional filename of an upload's raw report,
// used for the download's Content-Disposition.
func profileFilename(format string) string {
	if f, ok := profile.Lookup(format); ok && f.Filename != "" {
		return f.Filename
	}
	if format == "" {
		return "coverage.txt"
	}
	return "coverage." + format
}
