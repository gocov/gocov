package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// credentials is how a request to an upload endpoint authenticates
// (resolveCredentials): a bearer token, or in its place a forge-minted
// OIDC identity token, or — with neither — the workflow-run claim of a
// fork PR's GitHub Actions run, which the server verifies.
type credentials struct {
	Token string // empty on a tokenless or OIDC upload
	// OIDCToken is a forge-minted OIDC identity token, sent in place of a
	// bearer token when the workflow has the id-token permission but no
	// pasted GOCOV_TOKEN. Empty otherwise.
	OIDCToken string
	// Run is the workflow-run claim a tokenless upload authenticates
	// with; zero fields when a token is sent.
	Run runInfo
}

type uploadRequest struct {
	Server string
	credentials
	Format     string
	PathPrefix string
	Part       string
	Ignore     []string // ignore patterns, one `ignore` field each
	// Profiles are the coverage files the upload carries: one in the
	// common case, several of one format when a step has more than one
	// report, which the server merges into the upload's one report.
	Profiles     []profileFile
	Uploader     string
	UploaderKind string
	Build        buildInfo
	Meta         metaInfo
}

// uploadResponse mirrors the server's POST /api/v1/upload response.
type uploadResponse struct {
	ID           int64    `json:"id"`
	TotalPct     float64  `json:"total_pct"`
	CoveredStmts int64    `json:"covered_stmts"`
	TotalStmts   int64    `json:"total_stmts"`
	DeltaPct     *float64 `json:"delta_pct"`
	BuildStatus  string   `json:"build_status"`
	CodeInsights string   `json:"code_insights"`
	RepoCreated  bool     `json:"repo_created"`
	IgnoredFiles int      `json:"ignored_files"`
	// Files is how many coverage files the server merged into this upload,
	// sent when it was more than one.
	Files int    `json:"files"`
	Gate  string `json:"gate"`
	// GateFailed is the gate's verdict as a boolean; an older server does
	// not send it (see gateFailure).
	GateFailed bool `json:"gate_failed"`
	// Warnings are the server's non-fatal notices about how the commit's
	// merged report was built; an older server sends none.
	Warnings []string `json:"warnings"`
	// Part is this upload's normalized part name and Parts every part the
	// totals were merged from so far; an older server sends neither.
	Part  string   `json:"part"`
	Parts []string `json:"parts"`
	// Carried are the parts among Parts the commit did not upload, taken
	// from earlier commits; an older server sends none.
	Carried []carriedPart `json:"carried"`

	DiffPct          *float64 `json:"diff_pct"`
	DiffCoveredLines *int64   `json:"diff_covered_lines"`
	DiffTotalLines   *int64   `json:"diff_total_lines"`
	DiffStatus       string   `json:"diff_status"`
	PRComment        string   `json:"pr_comment"`
}

// gateFailure reports whether the server judged the commit to have failed
// its coverage gate, and the reasons it gave. gate_failed says so outright;
// a server from before that field sends only the verdict in words, "failed:
// <reasons>", so that prefix still counts. Nothing else in the CLI knows
// the wording.
func (r *uploadResponse) gateFailure() (reasons string, failed bool) {
	reasons, worded := strings.CutPrefix(r.Gate, "failed")
	return strings.TrimPrefix(reasons, ": "), r.GateFailed || worded
}

// carriedPart is a part the commit's report took from an earlier commit.
type carriedPart struct {
	Part   string `json:"part"`
	Commit string `json:"commit"`
}

// serverError is a non-2xx answer from the server, kept as a type so
// tokenless mode can tell a rejection (server said no, with a reason)
// from transport trouble.
type serverError struct {
	code int
	msg  string
}

func (e *serverError) Error() string {
	return fmt.Sprintf("server returned %d: %s", e.code, e.msg)
}

// missingProfile reports that the server found no `profile` field in the
// request. Sent several files, that is a server from before it took them:
// they went in `profiles`, which it does not read.
func (e *serverError) missingProfile() bool {
	return e.code == http.StatusBadRequest && strings.Contains(e.msg, "missing file field: profile")
}

// httpDoer is the slice of *http.Client the CLI's requests need, kept as
// an interface so tests can stub the OIDC mint.
type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// maxResponseBytes bounds how much of an answer the CLI reads: an upload
// receipt or an id-token is a few kilobytes, so anything past a megabyte
// is not a response worth holding in memory.
const maxResponseBytes = 1 << 20

// send performs req and returns the status and the bounded body, so
// callers keep only what the answer means to them.
func send(doer httpDoer, req *http.Request) (int, []byte, error) {
	resp, err := doer.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}

func upload(req uploadRequest) (*uploadResponse, error) {
	fields := sourceFields(req.Build, req.Meta, req.Part, req.Uploader, req.UploaderKind)
	fields.Set("format", req.Format)
	fields.Set("path_prefix", req.PathPrefix)
	fields["ignore"] = req.Ignore
	// One file goes in the field it always has. Several go in a field of
	// their own, so that a server from before it, which reads `profile`
	// alone, refuses them instead of quietly keeping the first.
	field := "profile"
	if len(req.Profiles) > 1 {
		field = "profiles"
	}
	files := make([]formFile, len(req.Profiles))
	for i, p := range req.Profiles {
		files[i] = formFile{field: field, name: cmp.Or(p.Name, "coverage.out"), data: p.Data}
	}
	body, err := postForm(req.Server, "/api/v1/upload", req.credentials, fields, files)
	if err != nil {
		return nil, err
	}
	var out uploadResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	return &out, nil
}

// keepMethod follows only the redirects that repeat the request as it was
// (307, 308). The others turn a POST into a GET without its body, and the
// page they land on — a server's sign-in page, when the endpoint is behind
// it — would be read as the server's answer.
func keepMethod(req *http.Request, via []*http.Request) error {
	if req.Method != via[0].Method {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// formFile is one file of an upload request.
type formFile struct {
	field, name string
	data        []byte
}

// sourceFields are the form fields every upload request sends: the commit
// and part its data is of, and where it came from.
func sourceFields(build buildInfo, meta metaInfo, part, uploader, uploaderKind string) url.Values {
	return url.Values{
		"repo":           {build.Repo},
		"commit":         {build.Commit},
		"branch":         {build.Branch},
		"pr_id":          {build.PRID},
		"part":           {part},
		"uploader":       {uploader},
		"uploader_kind":  {uploaderKind},
		"ci_provider":    {meta.CIProvider},
		"ci_run_url":     {meta.CIRunURL},
		"commit_message": {meta.CommitMessage},
		"commit_author":  {meta.CommitAuthor},
	}
}

// postForm posts a multipart request to path on server — fields, leaving
// out empty values, the form credential cred carries if any, then files —
// and returns the body of the 201 it expects. Any other answer is a
// *serverError.
func postForm(server, path string, cred credentials, fields url.Values, files []formFile) ([]byte, error) {
	switch {
	case cred.Token != "":
		// Bearer token authenticates; no form credential needed.
	case cred.OIDCToken != "":
		fields.Set("oidc_token", cred.OIDCToken)
	default:
		fields.Set("run_id", cred.Run.RunID)
		fields.Set("run_attempt", cred.Run.RunAttempt)
		fields.Set("head_repo", cred.Run.HeadRepo)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, vs := range fields {
		for _, v := range vs {
			if v == "" {
				continue
			}
			if err := mw.WriteField(k, v); err != nil {
				return nil, err
			}
		}
	}
	for _, f := range files {
		fw, err := mw.CreateFormFile(f.field, f.name)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(server, "/")+path, &buf)
	if err != nil {
		return nil, err
	}
	if cred.Token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cred.Token)
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())

	status, body, err := send(&http.Client{Timeout: 60 * time.Second, CheckRedirect: keepMethod}, httpReq)
	if err != nil {
		return nil, err
	}
	if status >= 300 && status < 400 {
		return nil, &serverError{code: status, msg: "the server redirected the upload instead of taking it: check the server URL, and that the server is recent enough for this command"}
	}
	if status != http.StatusCreated {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != "" {
			return nil, &serverError{code: status, msg: apiErr.Error}
		}
		return nil, &serverError{code: status, msg: string(body)}
	}
	return body, nil
}
