// The upload endpoint: the one write path into gocov. A CI job posts a
// coverage profile here, and this file runs it end to end — authenticate,
// read and validate the request, parse the profile, store it, merge the
// commit's parts, then report back to the uploader. The coverage pipeline
// itself is internal/core (Pipeline.Accept); registering a repo on its
// first upload lives next door in uploadrepo.go.

package server

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gocov/gocov/internal/core"
	"github.com/gocov/gocov/internal/ignore"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
	"github.com/gocov/gocov/internal/text"
)

// maxUploadBytes bounds the whole multipart request body.
const maxUploadBytes = 64 << 20

// formMemory is how much of a multipart upload is held in memory while it
// is parsed; file parts beyond it spill to temporary files, which the HTTP
// server removes when the request ends. It is well under maxUploadBytes so
// that an upload whose credential is a form field — read only after the
// whole body is parsed — cannot make the server hold the body in memory
// before it knows who sent it. (The standard library still allows up to
// 10 MiB of non-file fields on top; maxPreAuthUploads bounds that.)
const formMemory = 1 << 20

// maxPreAuthUploads bounds how many uploads without a bearer token may be
// reading and parsing their body at once. Their credential is a form
// field, so the body must be read before the request can be refused, and
// without a bound any number of anonymous clients could each hold one
// open. A slot is held only until the credential is checked; past the
// bound the request gets a 503 to retry.
const maxPreAuthUploads = 16

// uploadReadTimeout is how long an upload may take to send its body, so a
// client trickling bytes cannot hold a request (and a pre-auth slot)
// open indefinitely. Generous for a 64 MB profile from any CI runner.
const uploadReadTimeout = 2 * time.Minute

// maxProfilesPerUpload caps how many coverage files one upload may carry
// to be merged into its report. The request body is bounded as a whole
// (maxUploadBytes); this bounds the parsing and merging of very many small
// files, and is well above the reports one CI step produces.
const maxProfilesPerUpload = 100

// maxPartsPerCommit caps how many distinct parts one commit's merged report
// is built from. It bounds recompute cost (every upload re-reads and
// re-merges every part under the lock) and catches the -part $CI_JOB_ID
// mistake, where a varying part name accumulates parts without end. Well
// above any real matrix. A commit's test results have the same cap
// (testresults.go).
const maxPartsPerCommit = 50

// maxPRIDLen and maxPathPrefixLen bound, in bytes, the two fields that are
// kept with every upload as they are sent and that nothing else bounds. The
// store would keep megabytes of either, and the pages that list uploads
// would send them back. A pull request id is a number on every forge, and
// a path prefix is a module path or a checkout directory, which Linux
// holds to 4096 bytes. The branch's bound is store.MaxBranchLen.
const (
	maxPRIDLen       = 64
	maxPathPrefixLen = 4096
)

type uploadResponse struct {
	ID           int64    `json:"id"`
	TotalPct     float64  `json:"total_pct"`
	CoveredStmts int64    `json:"covered_stmts"`
	TotalStmts   int64    `json:"total_stmts"`
	DeltaPct     *float64 `json:"delta_pct,omitempty"`
	BuildStatus  string   `json:"build_status"`  // "posted", "skipped", "skipped: ...", "queued: ..." or "error: ..."
	CodeInsights string   `json:"code_insights"` // the same words as build_status
	// RepoCreated reports that this upload auto-registered the repo
	// through a workspace token.
	RepoCreated bool `json:"repo_created,omitzero"`

	// Gate reports the coverage-gate outcome: "passed" or
	// "failed: <reasons>". Omitted when the repo has no gate configured.
	Gate string `json:"gate,omitempty"`
	// GateFailed is that outcome for a client to branch on, under the name
	// the read API gives it (readapi.Report). Always sent, false included
	// (a passing gate, or a repo without one: Gate tells them apart), so
	// that a missing gate_failed can only mean an older server.
	GateFailed bool `json:"gate_failed"`

	// IgnoredFiles is how many report files the repo's and the request's
	// ignore patterns dropped before measuring. Omitted when none.
	IgnoredFiles int `json:"ignored_files,omitzero"`
	// Files is how many coverage files this upload carried, merged into
	// its one report. Omitted for the usual single file.
	Files int `json:"files,omitzero"`

	// Warnings carries non-fatal notices about how the merged report was
	// built — e.g. a diff-coverage file merged conservatively because its
	// parts disagreed. Omitted when there are none.
	Warnings []string `json:"warnings,omitempty"`

	// Part is this upload's part name as stored (normalized); Parts lists,
	// sorted, every part the merged totals above were built from so far.
	Part  string   `json:"part"`
	Parts []string `json:"parts"`
	// Carried names the parts among Parts the commit did not upload, taken
	// from earlier commits (the repo's carried parts). Omitted when none.
	Carried []carriedPartDTO `json:"carried,omitempty"`

	// PR-only fields, set when pr_id was part of the upload.
	DiffPct          *float64 `json:"diff_pct,omitempty"`
	DiffCoveredLines *int64   `json:"diff_covered_lines,omitempty"`
	DiffTotalLines   *int64   `json:"diff_total_lines,omitempty"`
	DiffStatus       string   `json:"diff_status,omitempty"` // "computed", "skipped: ..." or "error: ..."
	PRComment        string   `json:"pr_comment,omitempty"`  // the words of build_status, or "updated"
}

// mergeReach is every part a commit's merged report can be built from:
// the commit's own (CommitParts) and those the repo carries forward, each
// once — the set maxPartsPerCommit bounds.
func mergeReach(own, carried []string) []string {
	reach := slices.Clone(own)
	for _, name := range carried {
		if !slices.Contains(reach, name) {
			reach = append(reach, name)
		}
	}
	return reach
}

// carriedPartDTO is a part a commit's merged report took from an earlier
// commit, and the upload that measured it there.
type carriedPartDTO struct {
	Part     string `json:"part"`
	Commit   string `json:"commit"`
	UploadID int64  `json:"upload_id"`
}

// newCarriedPartDTOs is never nil, so a page's list reads [] rather than
// null; the upload response omits an empty one.
func newCarriedPartDTOs(carried []core.CarriedPart) []carriedPartDTO {
	out := make([]carriedPartDTO, 0, len(carried))
	for _, c := range carried {
		out = append(out, carriedPartDTO{Part: c.Part, Commit: c.CommitSHA, UploadID: c.UploadID})
	}
	return out
}

// knownCIProviders bounds the ci_provider field to the CI services the CLI
// detects — the three forges' own, and CircleCI — so the value is safe to
// key display labels off.
var knownCIProviders = map[string]bool{"github": true, "gitlab": true, "bitbucket": true, "circleci": true}

// buildUploadMeta assembles the upload's provenance from the request. The CLI
// sends the source fields (uploader, CI run, commit subject and author) from
// the CI environment; the server measures the profile size and its own
// processing time. Every field is optional and bounded — the values are
// attacker-influencable by any token holder and end up rendered on the
// upload page. filenames are the names of the coverage files the upload
// carried (fileName), and rawLen their size together.
func buildUploadMeta(r *http.Request, filenames []string, rawLen int, elapsed time.Duration) store.UploadMeta {
	m := store.UploadMeta{
		Uploader:      clip(r.FormValue("uploader"), 60),
		CommitMessage: clip(firstLine(r.FormValue("commit_message")), 200),
		CommitAuthor:  clip(r.FormValue("commit_author"), 120),
		ProfileName:   clip(profileNames(filenames), 200),
		ProfileBytes:  int64(rawLen),
		ProcessMillis: elapsed.Milliseconds(),
	}
	if len(filenames) > 1 {
		m.ProfileCount = len(filenames)
	}
	if kind := r.FormValue("uploader_kind"); kind == "cli" || kind == "action" {
		m.UploaderKind = kind
	}
	if p := strings.ToLower(r.FormValue("ci_provider")); knownCIProviders[p] {
		m.CIProvider = p
	}
	// Only keep an http(s) run URL; anything else could smuggle a
	// javascript: or data: link into the page's href.
	if raw := clip(r.FormValue("ci_run_url"), 500); raw != "" {
		if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			m.CIRunURL = raw
		}
	}
	return m
}

// displayFields are the form fields that are only ever shown: who uploaded,
// and the commit's subject and author. A commit written in Latin-1 has a
// subject that is not UTF-8, and its coverage is no worse for it, so these
// are not refused for what they carry (parseUploadBody): clip makes text
// of them, as it does of the files' names.
var displayFields = map[string]bool{"uploader": true, "commit_message": true, "commit_author": true}

// clip makes text of a string that is only shown (text.Clean), trims
// surrounding space and caps it to n runes.
func clip(s string, n int) string {
	s = strings.TrimSpace(text.Clean(s))
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n]))
	}
	return s
}

// firstLine returns the first line of s, so a multi-line commit message
// contributes only its subject.
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// maxFileNameLen is how much of a posted file's name is kept, in
// characters: as long as a file system lets a name be, so the name of a
// file a build wrote is whole. The header that carries it may be megabytes.
const maxFileNameLen = 255

// fileName is a posted file's name as the server uses it, which is only to
// show it: in an answer, in the log, in the upload's provenance and in the
// archive of an upload's files. It is the name's last element, without
// any directory the client put on it, made text of and cut to
// maxFileNameLen (clip). Every file is named through it where the request
// is read, so nothing after has the name the client sent.
func fileName(h *multipart.FileHeader) string {
	name := h.Filename
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return clip(name, maxFileNameLen)
}

// profileNames is the upload's coverage file as the provenance names it:
// the one file's name, or for several their count and each distinct name
// once, in the order they came ("3 files: a.out, b.out").
func profileNames(filenames []string) string {
	switch len(filenames) {
	case 0:
		return ""
	case 1:
		return filenames[0]
	}
	var names []string
	for _, name := range filenames {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return fmt.Sprintf("%d files: %s", len(filenames), strings.Join(names, ", "))
}

// handleUpload implements POST /api/v1/upload.
//
// Auth: Bearer token — either a per-repo token or a workspace token.
// With a workspace token the repo field is required; unknown repos under
// the workspace prefix are registered automatically. Without any token
// the request may instead claim a running GitHub Actions pull_request
// workflow, verified through the workspace's App installation (tokenless
// fork-PR uploads — tokenless.go). Multipart form: file field "profile";
// value fields repo, commit (required), branch (defaults to the repo's
// default branch), pr_id (optional), format (default "go").
//
// The body below is the flow and nothing else — authenticate, read the
// request, store what arrived, merge the commit's parts, answer the
// uploader, tell the forge — with each step's detail one call away.
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	// Not every ResponseWriter supports deadlines (test recorders do not);
	// the read is still capped by maxUploadBytes either way.
	_ = http.NewResponseController(w).SetReadDeadline(start.Add(uploadReadTimeout))
	auth, ok := s.authenticateUpload(w, r)
	if !ok {
		return
	}
	req, ok := s.readUploadRequest(w, r, auth)
	if !ok {
		return
	}
	meta := buildUploadMeta(r, req.filenames, req.profileBytes, time.Since(start))
	if !s.claimTokenless(w, r, auth, &req.uploadTarget, store.ClaimCoverage, &meta) {
		return
	}
	res, err := s.pipeline.Accept(r.Context(), core.Submission{
		Repo:       req.repo,
		Commit:     req.commit,
		Branch:     req.branch,
		PRID:       req.prID,
		Part:       req.part,
		Format:     req.format,
		PathPrefix: req.pathPrefix,
		Raw:        req.raw,
		Profile:    req.prof,
		Meta:       meta,
		Ignore:     req.ignore,
		Started:    start,
	})
	if err != nil {
		s.releaseTokenless(r, auth, &req.uploadTarget, store.ClaimCoverage)
		if errors.Is(err, ignore.ErrTooCostly) {
			// The patterns, matched against this report's paths, cost
			// more than one upload may spend: the input's fault.
			httpError(w, http.StatusUnprocessableEntity, "%v", err)
			return
		}
		if errors.Is(err, core.ErrAllIgnored) {
			// Bad input, not a server fault: the patterns left nothing
			// to measure. Say so rather than landing a 0% report.
			httpError(w, http.StatusBadRequest, "%v", err)
			return
		}
		s.internalError(w, "accepting upload", err)
		return
	}

	resp := uploadResponse{
		ID:           res.Upload.ID,
		TotalPct:     res.Merged.Upload.TotalPct,
		CoveredStmts: res.Merged.Upload.CoveredStmts,
		TotalStmts:   res.Merged.Upload.TotalStmts,
		DeltaPct:     res.Merged.Delta,
		RepoCreated:  req.repoCreated,
		GateFailed:   res.Merged.Verdict.Failed(),
		IgnoredFiles: res.Upload.Meta.IgnoredFiles,
		Files:        res.Upload.Meta.ProfileCount,
		DiffStatus:   res.DiffStatus,
		Warnings:     res.Merged.Warnings,
		Part:         res.Upload.Part,
		Parts:        res.Merged.Parts,
		Carried:      newCarriedPartDTOs(res.Merged.Carried),
		BuildStatus:  res.Push.BuildStatus,
		CodeInsights: res.Push.CodeInsights,
		PRComment:    res.Push.PRComment,
	}
	if res.Merged.Verdict.Configured {
		resp.Gate = res.Merged.Verdict.String()
	}
	if md := res.Merged.Upload.DiffCoverage; md != nil {
		resp.DiffPct = new(md.Percent())
		resp.DiffCoveredLines = &md.CoveredLines
		resp.DiffTotalLines = &md.TotalLines
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(resp)
}

// authFormCredential authenticates an upload without a bearer token. The
// credential is a form field, so it parses the body once and dispatches: a
// forge OIDC identity token (a repo's own CI, oidc.go), or a fork-PR
// workflow-run claim (tokenless.go). It holds one of maxPreAuthUploads
// slots while it does, and writes the error response itself; a false
// return means the response is written.
func (s *Server) authFormCredential(w http.ResponseWriter, r *http.Request) (*tokenlessClaim, *store.Repo, bool) {
	select {
	case s.preAuthUploads <- struct{}{}:
		defer func() { <-s.preAuthUploads }()
	default:
		w.Header().Set("Retry-After", "5")
		httpError(w, http.StatusServiceUnavailable, "too many uploads without a bearer token in progress; retry shortly")
		return nil, nil, false
	}
	if !s.parseUploadBody(w, r) {
		return nil, nil, false
	}
	if r.FormValue("oidc_token") != "" {
		repo, ok := s.authOIDC(w, r)
		return nil, repo, ok
	}
	return s.authTokenless(w, r)
}

// parseUploadBody caps and parses the multipart request body, writing the
// error response itself; a false return means the response is written.
// Every upload endpoint reads its fields through it (readUploadTarget), and
// the no-token paths call it first, to read their credential fields before
// the request proper is validated: ParseMultipartForm is idempotent, so the
// second call is a no-op.
//
// A field's value is the sender's bytes, and most fields name something the
// store is then asked about or told to keep — a repo, a branch, a pull
// request. One that is not text (text.Storable) is refused here, for every
// endpoint and every credential at once, rather than failing at the store.
// Only the fields that are shown and nothing else are let through, for clip
// to make text of.
func (s *Server) parseUploadBody(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(formMemory); err != nil {
		// The parser quotes a line it could not read, megabytes of it.
		httpError(w, http.StatusBadRequest, "%v", text.DecodeError("invalid multipart form", err))
		return false
	}
	for _, name := range slices.Sorted(maps.Keys(r.MultipartForm.Value)) {
		if displayFields[name] {
			continue
		}
		if _, found := text.Unstorable(r.MultipartForm.Value[name]); found {
			httpError(w, http.StatusBadRequest, "invalid field %q: want UTF-8 text with no NUL byte", name)
			return false
		}
	}
	return true
}

// uploadAuth is who sent an upload request (authenticateUpload): the repo
// its credential names — nil for a workspace token, which names its repo
// in the form — the workspace token's workspace, and, when the request
// carries no credential of its own, the fork PR's verified workflow run.
type uploadAuth struct {
	repo  *store.Repo
	ws    *store.Workspace
	claim *tokenlessClaim // non-nil on the tokenless path
}

// authenticateUpload authenticates a request to an upload endpoint, by a
// bearer token or, without one, by a credential in the form
// (authFormCredential), writing the refusal itself; a false second return
// means the response is written.
func (s *Server) authenticateUpload(w http.ResponseWriter, r *http.Request) (uploadAuth, bool) {
	token, hasToken := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if hasToken && token != "" {
		// Authenticate before touching the body so invalid tokens cost a
		// lookup, not a 64MB multipart parse. The tokenless paths cannot
		// have that luxury: their credentials are form fields.
		repo, ws, ok := s.lookupUploadToken(w, r, token)
		return uploadAuth{repo: repo, ws: ws}, ok
	}
	claim, repo, ok := s.authFormCredential(w, r)
	return uploadAuth{repo: repo, claim: claim}, ok
}

// uploadTarget is what every upload names: the repo, commit, branch, pull
// request and part its data belongs to, validated and normalized.
type uploadTarget struct {
	repo        *store.Repo
	repoCreated bool // the workspace token registered it just now

	commit string
	branch string
	prID   string
	part   string
}

// readUploadTarget parses the multipart body and reads the fields every
// upload endpoint shares, writing the error response itself; a false
// second return means the response is already written. It resolves the
// target repo, which a workspace token may register on the spot.
func (s *Server) readUploadTarget(w http.ResponseWriter, r *http.Request, auth uploadAuth) (*uploadTarget, bool) {
	if !s.parseUploadBody(w, r) {
		return nil, false
	}

	repo, repoCreated, ok := s.resolveUploadRepo(w, r, auth.repo, auth.ws, r.FormValue("repo"))
	if !ok {
		return nil, false
	}
	t := &uploadTarget{
		repo:        repo,
		repoCreated: repoCreated,
		commit:      r.FormValue("commit"),
		branch:      cmp.Or(r.FormValue("branch"), repo.DefaultBranch),
		prID:        r.FormValue("pr_id"),
	}
	if t.commit == "" {
		httpError(w, http.StatusBadRequest, "missing field: commit")
		return nil, false
	}
	if !commitRe.MatchString(t.commit) {
		httpError(w, http.StatusBadRequest, "invalid commit %q: want up to 64 alphanumeric, dot, dash or underscore characters", t.commit)
		return nil, false
	}
	// A branch and a pull request id are kept as they are sent: neither has
	// a shape to be held to, only a length. The branch is checked as
	// resolved, so a default branch saved before the settings forms had the
	// limit is refused here too.
	if !fieldFits(w, "branch", t.branch, store.MaxBranchLen) || !fieldFits(w, "pr_id", t.prID, maxPRIDLen) {
		return nil, false
	}

	// Omitting the part keeps the historical single-upload behaviour:
	// everything lands in core.DefaultPart.
	part, err := core.NormalizePart(r.FormValue("part"))
	if err != nil {
		httpError(w, http.StatusBadRequest, "%v", err)
		return nil, false
	}
	t.part = part
	return t, true
}

// fieldFits refuses, with a 400 that names the field, a form value longer
// than limit bytes; a false return means the response is written. The
// value is not echoed, being too long to be read.
func fieldFits(w http.ResponseWriter, field, value string, limit int) bool {
	if len(value) > limit {
		httpError(w, http.StatusBadRequest, "invalid %s: want at most %d bytes, got %d", field, limit, len(value))
		return false
	}
	return true
}

// claimTokenless marks a tokenless upload's provenance and claims its
// workflow run's (attempt, part) for kind, writing the refusal itself; a
// false return means the response is written. Uploads with a credential
// of their own pass through untouched.
func (s *Server) claimTokenless(w http.ResponseWriter, r *http.Request, auth uploadAuth, t *uploadTarget, kind store.ClaimKind, meta *store.UploadMeta) bool {
	claim := auth.claim
	if claim == nil {
		return true
	}
	// Server-set only: the flag drives the "unverified contributor
	// upload" badge and must not be settable through a form field.
	meta.Tokenless = true
	// Nor is the CI service a form field here: what was verified is a
	// GitHub Actions run, and the pipeline places a build by this field
	// (core's buildPR), which an anonymous caller must not steer.
	meta.CIProvider = "github"
	// One accept per (run, attempt, part) and kind: first verified upload
	// wins the claim, replays are refused. Claimed only after verification
	// so an unverifiable request cannot squat a real run's slot.
	won, err := s.store.ClaimTokenlessUpload(r.Context(), t.repo.ID, kind, claim.runID, claim.runAttempt, t.part)
	if err != nil {
		s.internalError(w, "claiming tokenless upload", err)
		return false
	}
	if !won {
		httpError(w, http.StatusConflict, "workflow run %d (attempt %d) already uploaded %s for part %q; ignoring the duplicate", claim.runID, claim.runAttempt, kind, t.part)
		return false
	}
	return true
}

// releaseTokenless frees a tokenless upload's claim when the upload did not
// land, so the CI job's retry is not locked out by this failure.
func (s *Server) releaseTokenless(r *http.Request, auth uploadAuth, t *uploadTarget, kind store.ClaimKind) {
	claim := auth.claim
	if claim == nil {
		return
	}
	if err := s.store.ReleaseTokenlessUpload(r.Context(), t.repo.ID, kind, claim.runID, claim.runAttempt, t.part); err != nil {
		s.log.Error("releasing tokenless claim", "repo", t.repo.Slug, "run", claim.runID, "err", err)
	}
}

// uploadRequest is one accepted coverage upload: the multipart form's
// fields after validation and normalization, the repo they resolved to,
// and the parsed profile with its totals. Everything the flow needs from
// the request is read once, here, so the handler never reaches back into r.
type uploadRequest struct {
	uploadTarget

	format     string
	pathPrefix string
	ignore     []string // the request's own ignore patterns, validated

	// filenames are the coverage files' names (fileName), for provenance,
	// and profileBytes their size together. raw is what is kept of them:
	// the one file as posted, or an archive of several.
	filenames    []string
	profileBytes int
	raw          []byte
	prof         *profile.Profile // the files' reports, merged into one
}

// readUploadRequest parses the multipart body and validates every field,
// writing the error response itself; a false second return means the
// response is already written. It also resolves the target repo (which a
// workspace token may register on the spot) and rejects a commit that has
// accumulated too many parts, because both answer the same question the
// validation does: is this upload one we accept at all?
func (s *Server) readUploadRequest(w http.ResponseWriter, r *http.Request, auth uploadAuth) (*uploadRequest, bool) {
	target, ok := s.readUploadTarget(w, r, auth)
	if !ok {
		return nil, false
	}
	req := &uploadRequest{
		uploadTarget: *target,
		pathPrefix:   strings.TrimSuffix(r.FormValue("path_prefix"), "/"),
	}
	if !fieldFits(w, "path_prefix", req.pathPrefix, maxPathPrefixLen) {
		return nil, false
	}
	repo := req.repo

	// Cap the distinct parts per commit before doing any work, so a runaway
	// part name (e.g. -part $CI_JOB_ID) can't accumulate parts unbounded.
	// Re-uploading an existing part is always allowed — it replaces. The
	// check runs outside the commit's recompute lock, so new parts arriving
	// at once at the cap can each pass it and overshoot by a few; the cap
	// guards against the unbounded case, which that cannot become. The
	// parts the repo carries forward count too: the merge may take any of
	// them, and uploading one replaces its carried stand-in rather than
	// adding to the merge.
	if parts, err := s.store.CommitParts(r.Context(), repo.ID, req.commit); err != nil {
		s.internalError(w, "counting commit parts", err)
		return nil, false
	} else if reach := mergeReach(parts, repo.CarryforwardParts); len(reach) >= maxPartsPerCommit && !slices.Contains(reach, req.part) {
		httpError(w, http.StatusBadRequest, "commit %s already has %d coverage parts, carried ones included (the maximum); check that the upload's part name is stable across CI jobs", req.commit, len(reach))
		return nil, false
	}

	// Ignore patterns ride as repeated `ignore` fields, each holding one
	// pattern or a comma/newline-separated list. Validated here so a typo
	// is a 400 with the reason rather than a silently unfiltered upload.
	for _, v := range r.Form["ignore"] {
		req.ignore = append(req.ignore, ignore.Parse(v)...)
	}
	if err := ignore.Validate(req.ignore); err != nil {
		httpError(w, http.StatusBadRequest, "%v", err)
		return nil, false
	}

	files, ok := readProfiles(w, r)
	if !ok {
		return nil, false
	}
	// An explicit format wins, for every file; otherwise each file's
	// content is sniffed. The files of one upload become one report under
	// one format and one path prefix, so the ones that can be told have to
	// agree: reports of different kinds are different parts. A file that
	// cannot be told is read as the others are, and as "go", the
	// historical default, when none can; the parser then says what is
	// wrong with it.
	explicit := r.FormValue("format")
	told := "" // the file that settled the format, for the refusal
	for _, f := range files {
		name := cmp.Or(explicit, profile.Detect(f.raw))
		if name == "" || name == req.format {
			continue
		}
		if req.format != "" {
			httpError(w, http.StatusBadRequest, "the files of one upload must share a format, and %s is %s where %s is %s: upload each format as its own part", f.name, name, told, req.format)
			return nil, false
		}
		req.format, told = name, f.name
	}
	req.format = cmp.Or(req.format, "go")
	format, ok := profile.Lookup(req.format)
	if !ok {
		httpError(w, http.StatusBadRequest, "unsupported format %q", req.format)
		return nil, false
	}
	profs := make([]*profile.Profile, len(files))
	for i, f := range files {
		prof, err := format.Parser.Parse(bytes.NewReader(f.raw))
		if err != nil {
			if len(files) > 1 {
				httpError(w, http.StatusUnprocessableEntity, "parsing %s profile %s: %v", req.format, f.name, err)
			} else {
				httpError(w, http.StatusUnprocessableEntity, "parsing %s profile: %v", req.format, err)
			}
			return nil, false
		}
		profs[i] = prof
		req.filenames = append(req.filenames, f.name)
		req.profileBytes += len(f.raw)
	}
	req.prof, req.raw = profs[0], files[0].raw
	if len(files) > 1 {
		// Merged before anything measures it, as the parts of a commit are
		// merged after: a statement any of the files covers is covered.
		req.prof = profile.Merge(profs...)
		var err error
		if req.raw, err = archiveProfiles(files); err != nil {
			s.internalError(w, "archiving the uploaded profiles", err)
			return nil, false
		}
	}
	return req, true
}

// postedProfile is one coverage file of an upload request, as posted,
// under its name as the server uses it (fileName).
type postedProfile struct {
	name string
	raw  []byte
}

// readProfiles reads the request's coverage files, writing the error
// response itself. One file comes in the `profile` field, as it always
// has; several come in repeated `profiles` fields. The second name is
// deliberate: a server from before it reads `profile` alone, so it refuses
// a request with several files instead of quietly keeping the first.
func readProfiles(w http.ResponseWriter, r *http.Request) ([]postedProfile, bool) {
	one, several := r.MultipartForm.File["profile"], r.MultipartForm.File["profiles"]
	switch {
	case len(one) == 0 && len(several) == 0:
		httpError(w, http.StatusBadRequest, "missing file field: profile")
		return nil, false
	case len(one) > 0 && len(several) > 0:
		httpError(w, http.StatusBadRequest, "send one coverage file as profile or several as profiles, not both")
		return nil, false
	case len(one) > 1:
		httpError(w, http.StatusBadRequest, "the profile field takes one coverage file: send several as profiles")
		return nil, false
	case len(several) > maxProfilesPerUpload:
		httpError(w, http.StatusBadRequest, "an upload takes up to %d coverage files, and this one has %d: split them across parts", maxProfilesPerUpload, len(several))
		return nil, false
	}
	headers := several
	if len(one) == 1 {
		headers = one
	}
	files := make([]postedProfile, 0, len(headers))
	for _, h := range headers {
		raw, err := readFormFile(h)
		if err != nil {
			httpError(w, http.StatusBadRequest, "reading profile: %v", err)
			return nil, false
		}
		files = append(files, postedProfile{name: fileName(h), raw: raw})
	}
	return files, true
}

func readFormFile(h *multipart.FileHeader) ([]byte, error) {
	f, err := h.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// archiveProfiles is what an upload of several coverage files keeps of
// them: a zip, each file under its name, since one upload has one raw
// blob. Reports of one name (a coverage.out per module) are numbered from
// the second on, so none replaces another in the archive. The files are
// stored as they came, not deflated: one file is kept that way too, and
// the upload does not wait on compressing up to maxUploadBytes.
func archiveProfiles(files []postedProfile) ([]byte, error) {
	size := 0
	for _, f := range files {
		size += len(f.raw) + 256 // the file, and room for its two headers
	}
	var buf bytes.Buffer
	buf.Grow(size)
	zw := zip.NewWriter(&buf)
	used := map[string]bool{}
	for _, f := range files {
		// The name is the client's, if only its last element (fileName):
		// never one that means a directory.
		base := f.name
		if base == "" || base == "." || base == ".." {
			base = "profile"
		}
		name := base
		for n := 2; used[name]; n++ {
			name = fmt.Sprintf("%d-%s", n, base)
		}
		used[name] = true
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			return nil, err
		}
		// Copied in, not handed to w.Write: code scanning follows a Write
		// on an io.Writer into every writer there is, the HTTP response's
		// among them, and reports the upload as echoed to its sender.
		if _, err := io.Copy(w, bytes.NewReader(f.raw)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// commitRe bounds commit identifiers: they appear in forge API paths and
// in blobstore cache keys, so separators are not welcome.
var commitRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
