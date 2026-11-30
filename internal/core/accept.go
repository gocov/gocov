// Accepting one upload: the whole path a parsed coverage profile takes
// once the transport has read and validated it — store the raw profile,
// measure the diff against the PR, evaluate the gate, persist the rows,
// merge the commit's parts and report the result to the forge.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gocov/gocov/internal/diffcov"
	"github.com/gocov/gocov/internal/forge"
	"github.com/gocov/gocov/internal/ignore"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

// ErrAllIgnored is returned by Accept when the ignore patterns matched
// every file in the report. A report with nothing left in it would land
// as 0% — failing the gate, painting the badge red and becoming the next
// delta's baseline — so it is refused instead, and the transport can tell
// the uploader why.
var ErrAllIgnored = errors.New("ignore patterns matched every file in the report")

// maxIgnoreWork caps the ignore-pattern matching one upload may cost, in
// ignore.Rules.Limit units (about a byte comparison each): a few seconds
// of CPU at most, and over twice what a 50,000-file report matched
// against 30 ordinary patterns needs. The patterns may come from the
// upload itself, and matching costs the product of pattern and path
// lengths, so without a cap one request could choose a cost many thousand
// times its size. Past it, Accept returns ignore.ErrTooCostly. A variable
// so tests can lower it.
var maxIgnoreWork int64 = 1 << 31

// Submission is one upload as the transport parsed it: the fields of the
// request after validation, and the profile they named. Anything that had
// to be read out of an HTTP request — the provenance metadata, the forge
// client the repo's workspace is connected through — is passed in rather
// than discovered here.
type Submission struct {
	Repo       *store.Repo
	Commit     string
	Branch     string
	PRID       string // empty when not a PR build
	Part       string
	Format     string
	PathPrefix string
	Raw        []byte
	Profile    *profile.Profile
	Meta       store.UploadMeta
	// Ignore is the upload's own ignore patterns (internal/ignore), applied
	// on top of the repo's. Validated by the transport.
	Ignore []string
	// Started is when the transport began receiving the request, so the
	// accept log can tell reading and parsing it apart from the pipeline.
	// Zero leaves read_parse_ms and total_ms out of the log.
	Started time.Time
}

// Result is what the uploader is told: the row that was stored, the merged
// view of the whole commit that everything outward-facing is driven from,
// and what each forge surface did with it.
type Result struct {
	Upload     *store.Upload
	Merged     *Merged
	DiffStatus string
	Push       PushResult
}

// Accept runs a submission through the pipeline. Reaching the forge is
// best effort throughout — an upload lands whether or not the workspace
// has a working connection, and the result says what happened instead.
//
// An error means the upload did not fully land, and the caller should say
// so: the CI client is expected to retry, and a retry is safe because
// every upload recomputes the whole commit.
func (p *Pipeline) Accept(ctx context.Context, sub Submission) (res *Result, err error) {
	t := newAcceptTimings(sub.Started)
	defer func() { p.logAccept(sub, t, res, err) }()
	sub.PRID = buildPR(sub.Repo, sub.Branch, sub.PRID, sub.Meta.CIProvider)

	// The client every forge surface below publishes through; nil when the
	// repo's workspace has no connection.
	fg := p.forgeFor(ctx, sub.Repo)
	// Re-ask the repo's visibility while a forge client is at hand — but
	// only when the cached answer has aged out, and never concurrently
	// with another request's ask, so a commit uploading many parts costs
	// one visibility round-trip whether they arrive in sequence or at once.
	if !visibilityFresh(sub.Repo, p.uploadVisibilityTTL()) {
		if fg == nil {
			// Nothing can re-verify a public answer: it no longer counts.
			p.closeUnverifiable(ctx, sub.Repo)
		} else {
			p.refreshVisibilityOnce(ctx, fg, sub.Repo)
		}
	}

	// Drop ignored files first, so that totals, per-file rows, diff
	// coverage, the gate and the merge all measure the same trimmed
	// report. The raw profile stored below is kept as posted.
	t.stage = "ignore"
	end := t.begin(&t.ignore)
	rules, ignored, err := applyIgnore(ctx, &sub)
	end()
	if err != nil {
		return nil, err
	}
	sub.Meta.IgnoredFiles = ignored

	covered, total := sub.Profile.Coverage()
	totalPct := profile.Percent(covered, total)

	// Diff coverage needs only the trimmed profile and a forge round trip,
	// so the PR diff is fetched while the gate baseline is read and the raw
	// profile is stored. An early return still waits for it, so the fetch
	// never outlives the request.
	var diffResult *diffcov.Result
	var diffStatus string
	var diffDone sync.WaitGroup
	defer diffDone.Wait()
	if sub.PRID != "" {
		diffDone.Go(func() {
			defer t.begin(&t.diff)()
			diffResult, diffStatus = p.diffCoverage(ctx, fg, sub.Repo, sub.PRID, sub.Profile, sub.Format, sub.PathPrefix, rules)
		})
	}

	t.stage = "gate_base"
	end = t.begin(&t.gateBase)
	dropBase, err := gateDropBase(ctx, p.Store, sub.Repo, sub.Commit, []string{sub.Part})
	end()
	if err != nil {
		return nil, err
	}
	t.stage = "blob"
	end = t.begin(&t.blob)
	blobKey, err := p.storeRaw(ctx, sub.Repo.ID, sub.Raw)
	end()
	if err != nil {
		return nil, fmt.Errorf("storing raw profile: %w", err)
	}
	diffDone.Wait()

	gate := EvaluateGate(sub.Repo.Gate, totalPct, dropBase, diffResult)
	upload, files := sub.rows(blobKey, diffResult, gate, dropBase, covered, total)
	t.stage = "insert"
	end = t.begin(&t.insert)
	err = p.Store.CreateUpload(ctx, upload, files)
	end()
	if err != nil {
		// The raw profile was already written; don't leave it orphaned.
		if delErr := p.Blobs.Delete(ctx, blobKey); delErr != nil {
			p.Log.Error("cleaning up blob after failed upload", "key", blobKey, "err", delErr)
		}
		return nil, fmt.Errorf("saving upload: %w", err)
	}

	// Recompute the commit's merged report from every part's latest upload
	// and drive all outward-facing surfaces from it, so a commit uploaded
	// in several parts reports its combined total, not the last part in.
	t.stage = "recompute"
	end = t.begin(&t.recompute)
	merged, err := p.Recompute(ctx, sub.Repo, upload)
	end()
	if err != nil {
		// The upload row is already committed; a recompute failure (including
		// the bounded-timeout case) is still reported as a failure so the CI
		// client sees the upload didn't fully land. It self-heals: the next
		// part's upload — or a retry of this one — recomputes the commit again.
		return nil, fmt.Errorf("computing merged report: %w", err)
	}

	t.stage = "push"
	end = t.begin(&t.push)
	push := p.Push(ctx, fg, sub.Repo, upload, merged)
	end()
	return &Result{
		Upload:     upload,
		Merged:     merged,
		DiffStatus: diffStatus,
		Push:       push,
	}, nil
}

// diffCoverage fetches the PR diff from the forge and intersects it
// with the parsed profile. Best effort: any failure is reported in the
// returned status, never as an upload error.
func (p *Pipeline) diffCoverage(ctx context.Context, fg forge.Forge, repo *store.Repo, prID string, prof *profile.Profile, format, pathPrefix string, ignored *ignore.Rules) (*diffcov.Result, string) {
	if fg == nil {
		return nil, "skipped: no forge connection"
	}
	diffText, err := fg.GetPRDiff(ctx, repo.Slug, prID)
	if errors.Is(err, forge.ErrNotImplemented) {
		return nil, "skipped: diff not supported by forge"
	}
	if err != nil {
		p.Log.Error("fetch PR diff", "repo", repo.Slug, "pr", prID, "err", err)
		return nil, "error: fetching PR diff: " + err.Error()
	}
	added, err := diffcov.ParseUnifiedDiff(strings.NewReader(diffText))
	if err != nil {
		p.Log.Error("parse PR diff", "repo", repo.Slug, "pr", prID, "err", err)
		return nil, "error: parsing PR diff: " + err.Error()
	}

	files := make([]diffcov.FileBlocks, 0, len(prof.Files))
	for _, f := range prof.Files {
		files = append(files, diffcov.FileBlocks{Path: f.Path, Blocks: f.Blocks})
	}
	result := diffcov.Compute(files, added, pathPrefix)

	// Keep only source files in the "changed but no coverage data" list;
	// docs, configs etc. are expected to be absent from the profile. So
	// are test files, which no report measures, and ignored files — they
	// were dropped from the profile above, and flagging them as untested
	// would count them against the PR after all. So are files of a
	// language this report does not measure, which another part covers.
	if len(result.UnmatchedFiles) > 0 {
		f, _ := profile.Lookup(format)
		expected := f.ExpectsCoverage(prof)
		result.UnmatchedFiles = slices.DeleteFunc(result.UnmatchedFiles, func(p string) bool {
			return ignored.Match(p, "") || !expected(p) // diff paths are repo-relative already
		})
	}
	return result, "computed"
}

// applyIgnore removes from the profile every file the repo's and the
// upload's ignore patterns match, returning the compiled rules (nil when
// there are none) and how many files went. Both pattern lists were
// validated where they came in (the settings form, the upload request),
// so a compile error here is a bug, not bad input. Matching runs under
// maxIgnoreWork and stops early when ctx is done.
func applyIgnore(ctx context.Context, sub *Submission) (*ignore.Rules, int, error) {
	patterns := slices.Concat(sub.Repo.IgnorePaths, sub.Ignore)
	if len(patterns) == 0 {
		return nil, 0, nil
	}
	rules, err := ignore.Compile(patterns)
	if err != nil {
		return nil, 0, fmt.Errorf("ignore patterns: %w", err)
	}
	rules.Limit(maxIgnoreWork)
	kept := make([]profile.File, 0, len(sub.Profile.Files))
	for i, f := range sub.Profile.Files {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
		}
		if !rules.Match(f.Path, sub.PathPrefix) {
			kept = append(kept, f)
		}
		if err := rules.Err(); err != nil {
			return nil, 0, err
		}
	}
	ignored := len(sub.Profile.Files) - len(kept)
	sub.Profile.Files = kept
	if ignored > 0 && len(sub.Profile.Files) == 0 {
		return nil, 0, ErrAllIgnored
	}
	return rules, ignored, nil
}

func (p *Pipeline) storeRaw(ctx context.Context, repoID int64, raw []byte) (string, error) {
	key := fmt.Sprintf("profiles/%d/%s", repoID, RandomHex(16))
	if err := p.Blobs.Put(ctx, key, raw); err != nil {
		return "", err
	}
	return key, nil
}

// forgeFor resolves the client the repo's workspace is connected through:
// nil when it has no connection, or when the deployment offers no
// one-click connect at all.
func (p *Pipeline) forgeFor(ctx context.Context, repo *store.Repo) forge.Forge {
	if p.Forges == nil {
		return nil
	}
	return p.Forges.For(ctx, repo)
}

// rows turns the submission into the upload row and its per-file rows.
//
// The upload row keeps its own single-part gate result (its gate_failed
// column still feeds the per-upload web views); the response, forge
// status, gate and PR comment are driven by the merged report computed
// after the row is stored.
func (sub Submission) rows(blobKey string, diff *diffcov.Result, gate Verdict, gateBase *float64, covered, total int64) (*store.Upload, []*store.UploadFile) {
	upload := &store.Upload{
		RepoID:       sub.Repo.ID,
		CommitSHA:    sub.Commit,
		Branch:       sub.Branch,
		PRID:         sub.PRID,
		Format:       sub.Format,
		TotalPct:     profile.Percent(covered, total),
		CoveredStmts: covered,
		TotalStmts:   total,
		RawBlobKey:   blobKey,
		DiffCoverage: diff,
		GateFailed:   gate.Failed(),
		GateBasePct:  gateBase,
		Gate:         new(sub.Repo.Gate),
		PathPrefix:   sub.PathPrefix,
		Part:         sub.Part,
		Meta:         sub.Meta,
	}
	files := make([]*store.UploadFile, 0, len(sub.Profile.Files))
	for i := range sub.Profile.Files {
		files = append(files, newUploadFile(&sub.Profile.Files[i]))
	}
	return upload, files
}

// newUploadFile is a profile file as the store keeps it, with its counts.
func newUploadFile(f *profile.File) *store.UploadFile {
	c, t := f.Coverage()
	return &store.UploadFile{
		Path:         f.Path,
		Pct:          profile.Percent(c, t),
		CoveredStmts: c,
		TotalStmts:   t,
		Blocks:       f.Blocks,
	}
}
