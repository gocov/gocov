// Package forge abstracts VCS-host integrations: Bitbucket, GitHub and
// GitLab each implement Forge in their own subpackage. No forge-specific
// types or URLs may leak out of the concrete implementations, and a test
// holds the code to it: apart from the server's wiring, nothing imports
// them (TestOnlyWiringImportsConcreteForges).
package forge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// The forges gocov knows, by the name each goes by wherever a forge is
// named: a repo's, a workspace's and a user's Forge, a sign-in provider's
// Name, the {forge} segment of a URL. The values are stored and linked to,
// so they never change.
const (
	Bitbucket = "bitbucket"
	GitHub    = "github"
	GitLab    = "gitlab"
)

// MaxDiffBytes bounds the PR or MR diff a forge client fetches; a larger
// diff is an error rather than a silently truncated one.
const MaxDiffBytes = 32 << 20

// MaxFileBytes bounds the source file a forge client fetches for the
// source view. It sits above the view's own display limit (1 MiB), so a
// file just past that limit still arrives and is turned away with a
// reason instead of a failed fetch.
const MaxFileBytes = 2 << 20

// ErrNotImplemented is returned by forge methods an implementation does not
// support yet.
var ErrNotImplemented = errors.New("forge: not implemented")

// ErrRepoNotFound is returned when the forge reports that a repository
// does not exist (e.g. a 404 while asking for its default branch).
var ErrRepoNotFound = errors.New("forge: repository not found")

// RepoNotFound wraps ErrRepoNotFound around the slug the forge answered
// 404 for, so the missing repository reads the same whichever forge
// reported it.
func RepoNotFound(repoSlug string) error {
	return fmt.Errorf("%w: %s", ErrRepoNotFound, repoSlug)
}

// FileNotFound wraps ErrRepoNotFound around a path absent at a commit.
// The repository sentinel covers files too: to the source view a file
// the forge cannot produce is the same "nothing to show" as a
// repository it cannot find.
func FileNotFound(path, commitSHA string) error {
	return fmt.Errorf("%w: %s at %s", ErrRepoNotFound, path, commitSHA)
}

// ErrCredentialsRevoked is returned when the forge rejects the stored
// connection itself — an uninstalled GitHub App, a revoked OAuth grant —
// rather than a single call. The connection is gone, not misconfigured:
// callers degrade like missing credentials and surface a reconnect
// prompt instead of retrying.
var ErrCredentialsRevoked = errors.New("forge: credentials revoked")

// Grant is one issued (or refreshed) token set of a workspace-connect
// OAuth grant — the shape Bitbucket and GitLab grants share, so the code
// that refreshes and stores them runs once for both.
type Grant struct {
	// Account is the username of the granting account; statuses and
	// comments posted through the grant visibly carry it. Empty on
	// refreshes.
	Account      string
	AccessToken  string
	RefreshToken string
	// TTL is how long the access token lives.
	TTL time.Duration
}

// RunClaim is what a tokenless upload asserts about itself: "I am run
// RunID, attempt RunAttempt, of a pull-request build on RepoSlug, building
// pull request PRNumber at HeadSHA from the fork HeadRepo". RepoSlug is the
// upstream repo the upload targets, HeadRepo the fork the PR head lives on,
// and HeadSHA the PR head commit — never a throwaway merge commit. The
// forge whose CI issued the run verifies the claim; the type lives here so
// that the code passing a claim along imports no forge implementation.
type RunClaim struct {
	RepoSlug   string
	RunID      int64
	RunAttempt int64
	PRNumber   int64
	HeadSHA    string
	HeadRepo   string
}

// ClaimRejectedError is a definitive verification failure of a RunClaim:
// the forge was reached and the claim did not hold up. Reason is safe to
// show the uploader — a rejection is never silent. Any other error from a
// verification is transient (network, a forge 5xx) and worth retrying.
type ClaimRejectedError struct {
	Reason string
}

func (e *ClaimRejectedError) Error() string {
	return "forge: tokenless claim rejected: " + e.Reason
}

// Repo visibility values, mapped by each implementation from its native
// field. Anything the forge restricts to signed-in accounts (e.g. a
// GitLab "internal" project) is private.
const (
	VisibilityPublic  = "public"
	VisibilityPrivate = "private"
)

// Build status states, mapped by each implementation to its native values.
const (
	StateSuccessful = "successful"
	StateFailed     = "failed"
	StateInProgress = "in_progress"
)

// BuildStatus is a commit build status entry.
type BuildStatus struct {
	Key         string // stable identifier, e.g. "gocov/coverage"
	State       string // one of the State* constants
	Name        string // short human-readable name
	Description string // e.g. "coverage: 87.5% (+1.2%)"
	URL         string // link back to the coverage report
}

// Report results, mapped by each implementation to its native values.
// An empty result means the report carries data without a verdict.
const (
	ReportPassed = "passed"
	ReportFailed = "failed"
)

// Report data value kinds.
const (
	DataPercentage = "percentage" // float64 between 0 and 100
	DataNumber     = "number"     // float64
	DataText       = "text"       // string
)

// ReportData is one key figure shown on a commit report.
type ReportData struct {
	Title string
	Type  string // one of the Data* constants
	Value any    // float64 for percentage/number, string for text
}

// Report is a code-quality report card attached to a commit, surfaced by
// forges next to the pull requests that contain the commit.
type Report struct {
	Title   string
	Details string
	Result  string // ReportPassed, ReportFailed or "" for no verdict
	Link    string // link back to the full report
	Data    []ReportData
}

// Annotation is one finding of a Report, anchored to a source line or,
// when Line is 0, to the file as a whole.
type Annotation struct {
	Path string // repo-relative file path, as it appears in the PR diff
	Line int    // 1-based line in the new file version; 0 = file-level
	// EndLine closes the range a finding spans; 0 or Line for a single
	// line. Forges without range support anchor at Line and ignore it.
	EndLine int
	Summary string
}

// Forge is the VCS-host integration surface used by the server.
type Forge interface {
	// PostBuildStatus writes a build status onto a commit.
	PostBuildStatus(ctx context.Context, repoSlug, commitSHA string, status BuildStatus) error
	// PostPRComment adds a comment to a pull request.
	PostPRComment(ctx context.Context, repoSlug, prID, body string) error
	// FindPRComment returns the id of the newest non-deleted top-level
	// PR comment whose raw content starts with prefix, or "" when there
	// is none. Used to update a previously posted comment in place; a
	// look-alike comment by another author must never capture the slot —
	// either by the implementation matching the credential account, or
	// by the forge rejecting UpdatePRComment on foreign comments (the
	// caller then falls back to posting a fresh comment).
	FindPRComment(ctx context.Context, repoSlug, prID, prefix string) (string, error)
	// UpdatePRComment replaces the body of an existing PR comment.
	UpdatePRComment(ctx context.Context, repoSlug, prID, commentID, body string) error
	// GetPRDiff returns the unified diff of a pull request.
	GetPRDiff(ctx context.Context, repoSlug, prID string) (string, error)
	// GetDefaultBranch returns the repository's main branch name, used
	// when auto-registering repos on first upload.
	GetDefaultBranch(ctx context.Context, repoSlug string) (string, error)
	// GetRepoVisibility reports whether the repository is world-readable
	// on the forge: VisibilityPublic or VisibilityPrivate. It decides
	// whether the repo's report pages may be served anonymously.
	GetRepoVisibility(ctx context.Context, repoSlug string) (string, error)
	// GetRepoID returns the forge's own stable identifier for the repo —
	// the id that a forge OIDC token names the repo by when its claims
	// carry an opaque id rather than the slug (Bitbucket's repository
	// UUID). Forges whose OIDC tokens already name the repo by slug return
	// ErrNotImplemented; the caller then has nothing to resolve.
	GetRepoID(ctx context.Context, repoSlug string) (string, error)
	// GetFileContent returns a file's raw content at a commit, used by
	// the source view. Returns ErrRepoNotFound-wrapped errors when the
	// file does not exist at that commit.
	GetFileContent(ctx context.Context, repoSlug, commitSHA, path string) ([]byte, error)
	// PublishReport creates or replaces the commit's coverage report
	// together with its annotations. Replace semantics are part of the
	// contract: re-publishing must leave no report duplicates and no
	// annotations from an earlier publish behind.
	PublishReport(ctx context.Context, repoSlug, commitSHA string, report Report, annotations []Annotation) error
}
