// Package store defines the storage interface and its domain types.
// Implementations: postgres (production), memory (tests and the
// gocov-preview harness).
package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gocov/gocov/internal/diffcov"
	"github.com/gocov/gocov/internal/profile"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("store: not found")

// Gate holds the optional coverage requirements enforced on uploads.
// A nil field means that rule is not applied.
type Gate struct {
	// MinCoverage is the minimum acceptable total coverage percentage.
	MinCoverage *float64
	// MinDiffCoverage is the minimum acceptable diff coverage percentage
	// for PR uploads with executable changed lines.
	MinDiffCoverage *float64
	// MaxCoverageDrop is how many percentage points total coverage may
	// fall relative to the comparison baseline; 0 forbids any drop.
	MaxCoverageDrop *float64
}

// JudgedGate is the gate a row was judged against: the one recorded with
// it, or — for rows from before gates were recorded — current, the repo's
// gate today, which is all there is to go on.
func JudgedGate(recorded *Gate, current Gate) Gate {
	if recorded != nil {
		return *recorded
	}
	return current
}

// Configured reports whether any gate rule is set.
func (g Gate) Configured() bool {
	return g.MinCoverage != nil || g.MinDiffCoverage != nil || g.MaxCoverageDrop != nil
}

// RepoRef names a repo the way its URLs do: forge, then slug.
type RepoRef struct {
	Forge string
	Slug  string
}

// Workspace groups repos under a slug prefix ("workspace" in
// "workspace/repo"). Its token authorizes uploads for every repo with
// that prefix; unknown repos are auto-registered on first upload.
type Workspace struct {
	ID     int64
	Forge  string // "bitbucket", "github" or "gitlab"; auto-created repos inherit it
	Prefix string // e.g. "myworkspace"
	Token  string
	// DefaultBranch is assigned to auto-created repos when the forge
	// cannot be asked for the real one.
	DefaultBranch string
	// Gate is copied to auto-created repos at registration time.
	Gate Gate
	// ReportRetentionDays is how long coverage uploads are kept before
	// pruning; 0 keeps them forever. Recorded from the settings UI; the
	// job that prunes on it lands separately, and must keep every upload a
	// newer commit report carries forward (CommitReport.CarriedUploadIDs).
	ReportRetentionDays int
	// GitHubInstallationID links the workspace to a GitHub App
	// installation (One-Click Connect); 0 when not connected. When
	// set, installation tokens outrank every stored credential.
	GitHubInstallationID int64
	// GitHubAppBroken marks a connection whose installation token was
	// refused — the app was uninstalled or suspended on GitHub. Set
	// lazily on the first failing mint, cleared on reconnect or when a
	// mint succeeds again; the settings page renders it as "reconnect".
	GitHubAppBroken bool
	// Grant is the workspace's Bitbucket or GitLab connect grant (One-Click
	// Connect), whichever forge the workspace is on; zero on GitHub,
	// which connects through the app installation above, and when not
	// connected.
	Grant     Grant
	CreatedAt time.Time
}

// Grant is a Bitbucket or GitLab workspace-connect grant as stored.
type Grant struct {
	// Account is the username of the account that granted the connect;
	// posts visibly carry this identity. Empty when not connected.
	Account string
	// RefreshToken is the grant's rotating refresh token, encrypted at
	// rest by the postgres store (AES-GCM under GOCOV_SECRET_KEY). Empty
	// when not connected — or when decryption failed, in which case
	// Broken is set on the loaded struct so the UI asks for a reconnect
	// instead of erroring.
	RefreshToken string
	// Broken mirrors Workspace.GitHubAppBroken: set lazily when a refresh
	// comes back invalid_grant.
	Broken bool
}

// Repo visibility values, as the forge last reported them. The empty
// string means the forge has never been asked; everything but "public"
// is treated as private.
const (
	VisibilityPublic  = "public"
	VisibilityPrivate = "private"
)

// Repo is a tracked repository. Slug is namespaced ("workspace/repo").
type Repo struct {
	ID            int64
	Forge         string // "bitbucket", "github" or "gitlab"
	Slug          string
	Token         string // per-repo upload token
	DefaultBranch string
	// Gate holds the repo's coverage requirements; violations turn the
	// pushed build status into a failure.
	Gate Gate
	// Visibility caches what the forge last reported about the repo:
	// VisibilityPublic or VisibilityPrivate. Refreshed on upload and
	// re-verified in the background when report pages are served
	// anonymously on a stale answer; empty until the forge has been
	// asked, which counts as private.
	Visibility string
	// VisibilityCheckedAt is when the forge last answered the visibility
	// question (stamped by SetRepoVisibility); zero when it never has.
	// Both freshness windows — the upload path's skip and the serving
	// path's background re-verification — count from it.
	VisibilityCheckedAt time.Time
	// PublicReportsDisabled is the repo-settings "Public reports" switch,
	// inverted so the zero value keeps the default: a public repo's
	// report pages are anonymously viewable unless a member turns them off.
	PublicReportsDisabled bool
	// IgnorePaths are the repo's ignore patterns (internal/ignore): report
	// paths matching any of them are dropped from every upload before its
	// totals, diff coverage, gate and merge are computed. Validated on
	// save; the upload path may add its own on top.
	IgnorePaths []string
	// CarryforwardParts names the parts (normalized, as core.NormalizePart
	// leaves them) a commit that did not upload them takes from the
	// branch's earlier reports, so a CI that runs some jobs only when their
	// paths change keeps a whole merged report (core.Pipeline.Recompute).
	CarryforwardParts []string
	CreatedAt         time.Time
}

// ReportsPublic reports whether the repo's report pages may be served to
// anonymous visitors: the forge says the repo is public and the repo's
// "Public reports" switch has not been turned off. The instance-level
// switch (GOCOV_PUBLIC_REPORTS) is the server's to apply on top.
func (r *Repo) ReportsPublic() bool {
	return r.Visibility == VisibilityPublic && !r.PublicReportsDisabled
}

// MaxBranchLen is the longest branch name, in bytes, that a store is sure
// to keep. Uploads, commit reports and test runs are indexed by branch,
// and Postgres bounds an index row at about 2.7 KB: a longer name fails
// the write unless it happens to compress. A handler that keeps a branch
// a request names (an upload's, a settings form's default) refuses one
// past this; it is four times what GitHub lets a ref be (255 bytes), so
// no build's branch comes near it. Looking a longer one up is harmless.
// A report's file path has the same bound for the same reason, and it is
// declared where the parsers that hold reports to it can see it:
// profile.MaxPathLen.
const MaxBranchLen = 1024

// Upload is one coverage report for a commit.
type Upload struct {
	ID           int64
	RepoID       int64
	CommitSHA    string
	Branch       string
	PRID         string // empty when not a PR build
	Format       string
	TotalPct     float64
	CoveredStmts int64
	TotalStmts   int64
	RawBlobKey   string // blobstore key of the raw profile
	// DiffCoverage is set for PR uploads when the PR diff could be
	// fetched from the forge; nil otherwise.
	DiffCoverage *diffcov.Result
	// GateFailed marks uploads that violated the coverage gate; they are
	// excluded from comparison baselines.
	GateFailed bool
	// GateBasePct is the default-branch total the gate's drop rule compared
	// against; nil when the rule was off, had no base, or the upload
	// predates it being recorded.
	GateBasePct *float64
	// Gate is the gate the upload was judged against, whatever the repo's
	// gate has become since; nil on uploads judged before it was recorded
	// (JudgedGate falls back to the current one).
	Gate *Gate
	// PathPrefix maps profile paths to repo-relative paths (e.g. the Go
	// module path), as sent with the upload.
	PathPrefix string
	// Part names the slice of the commit this upload covers (e.g. "backend",
	// "frontend"). Uploads with no explicit part carry "default". The merged
	// report reads the latest upload per (commit, part), so re-uploading a
	// part replaces it rather than accumulating.
	Part      string
	CreatedAt time.Time
	// Meta carries optional provenance captured at upload time — who
	// uploaded, from which CI run, how the profile arrived. Every field is
	// best-effort: uploads made before it was recorded, or through the raw
	// API, leave it empty.
	Meta UploadMeta
}

// UploadMeta is the optional provenance of an upload, stored as JSON. The
// CLI fills the source fields from the CI environment and git; the server
// fills the profile size, filename and its own processing time.
type UploadMeta struct {
	Uploader      string `json:"uploader,omitempty"`       // e.g. "gocov v0.9.2"
	UploaderKind  string `json:"uploader_kind,omitempty"`  // "cli" or "action"
	CIProvider    string `json:"ci_provider,omitempty"`    // "github", "gitlab", "bitbucket", "circleci"
	CIRunURL      string `json:"ci_run_url,omitempty"`     // link to the CI run
	CommitMessage string `json:"commit_message,omitempty"` // first line of the commit message
	CommitAuthor  string `json:"commit_author,omitempty"`  // commit author display name
	ProfileName   string `json:"profile_name,omitempty"`   // original uploaded filename; for several, their count and names
	ProfileBytes  int64  `json:"profile_bytes,omitzero"`   // raw profile size, of every file together
	// ProfileCount is how many coverage files the upload carried when it
	// was more than one: they were merged into its one report, and its raw
	// blob is a zip of them rather than a profile. Counted by the server,
	// never read from a request field: the download is served by it.
	ProfileCount  int   `json:"profile_count,omitzero"`
	ProcessMillis int64 `json:"process_millis,omitzero"` // server processing time
	// Tokenless marks an upload authenticated by workflow-run
	// verification instead of a bearer token (a fork PR's CI). Set by
	// the server only, never from a request field: the UI renders it as
	// "unverified contributor upload".
	Tokenless bool `json:"tokenless,omitzero"`
	// IgnoredFiles is how many report files the repo's and the upload's
	// ignore patterns dropped before the upload was measured; 0 when none
	// matched or no pattern was set.
	IgnoredFiles int `json:"ignored_files,omitzero"`
}

// User is a web UI account, identified by the forge account it signed in
// with. Users are provisioned just-in-time on first authorized login; no
// passwords are ever stored.
type User struct {
	ID    int64
	Forge string // the forge the user signed in with: "bitbucket", "github" or "gitlab"
	// ForgeUUID is the forge's stable account identifier (survives
	// renames). Unique per forge.
	ForgeUUID   string
	Email       string
	DisplayName string
	// ForgeWorkspaces are the workspace slugs the forge reported at the
	// last sign-in. OAuth tokens are discarded at login, so this
	// snapshot is what the registration page renders from; it goes stale
	// until the next login, never fresher.
	ForgeWorkspaces []string
	// ForgeOwnedWorkspaces is the subset of ForgeWorkspaces the account
	// administers on the forge, captured alongside it.
	ForgeOwnedWorkspaces []string
	CreatedAt            time.Time
	LastLoginAt          time.Time
}

// Owns reports whether the repo belongs to this workspace: same forge,
// slug below the prefix. Repos carry no workspace id; this is the tie
// by convention, and DeleteWorkspace cascades by the same rule.
func (w *Workspace) Owns(r *Repo) bool {
	return r.Forge == w.Forge && strings.HasPrefix(r.Slug, w.Prefix+"/")
}

// Role is what a membership lets its holder do in a workspace. It mirrors
// the forge's own role for the account and is re-synced at every sign-in.
type Role string

const (
	// RoleOwner administers the workspace: tokens, gates, forge
	// connection, deletion.
	RoleOwner Role = "owner"
	// RoleMember sees the workspace's reports and nothing more.
	RoleMember Role = "member"
)

// Membership is one user's seat in one workspace.
type Membership struct {
	WorkspaceID int64
	Role        Role
}

// Session is a server-side web UI session. Only a hash of the session
// token is stored, never the token itself.
type Session struct {
	TokenHash string
	UserID    int64
	CreatedAt time.Time
	ExpiresAt time.Time
}

// OAuthCode is an authorization code the MCP connector's sign-in issued
// (internal/server/mcpauth.go): a one-time, short-lived claim, exchanged at
// the token endpoint for an MCPToken. Only a hash of the code is stored.
type OAuthCode struct {
	CodeHash string
	UserID   int64
	// ClientID and RedirectURI are what the code was issued to; the
	// exchange must name the same ones.
	ClientID    string
	RedirectURI string
	// CodeChallenge is the PKCE S256 challenge the exchange's verifier
	// must hash to.
	CodeChallenge string
	ExpiresAt     time.Time
}

// MCPToken is an access token an MCP client (a claude.ai connector, say)
// reads reports with on its user's behalf. It reads what its user may see
// and nothing more: it is no web session and changes nothing. Only a hash
// of the token is stored.
type MCPToken struct {
	TokenHash string
	UserID    int64
	// ClientName is what the client called itself when it registered.
	ClientName string
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// CommitReport is the merged coverage of a commit, derived from the latest
// upload of each part and recomputed on every upload. It is the source of
// truth for status, gate, PR comment, insights, badge and trend, so a
// commit whose parts arrive in separate CI jobs reports their combined
// total rather than whichever part uploaded last. A commit with a single
// upload has a single-part report equal to that upload.
type CommitReport struct {
	ID           int64
	RepoID       int64
	CommitSHA    string
	Branch       string
	PRID         string // empty when not a PR build
	TotalPct     float64
	CoveredStmts int64
	TotalStmts   int64
	// GateFailed marks reports that violated the coverage gate; they are
	// excluded from comparison baselines, the same rule uploads carried.
	GateFailed bool
	// GateBasePct is the default-branch total the gate's drop rule compared
	// against, as on Upload.
	GateBasePct *float64
	// Gate is the gate the report was judged against, as on Upload.
	Gate *Gate
	// DiffCoverage is the merged diff coverage for PR commits; nil otherwise.
	DiffCoverage *diffcov.Result
	// PartCount is how many parts (distinct upload parts) fed the report,
	// those carried forward included.
	PartCount int
	// CarriedUploadIDs are the uploads of earlier commits the report took
	// the parts it did not receive from (Repo.CarryforwardParts) — one per
	// carried part, each the upload that actually measured it. Empty when
	// nothing was carried.
	CarriedUploadIDs []int64
	// UploadID is the latest upload that fed this report — for a commit
	// the default branch keeps, that branch's own latest build of it
	// (core.Pipeline.Recompute); the trend links a point to its upload
	// detail page through it.
	UploadID int64
	// CreatedAt is the commit's first upload; UpdatedAt moves with every
	// upload merged into the report, so it is the commit's last upload.
	CreatedAt time.Time
	UpdatedAt time.Time
}

// UploadFile is per-file coverage within an upload. Blocks keep the full
// normalized block data so diff coverage can be computed later.
type UploadFile struct {
	UploadID int64
	// Path is the file's path as its report names it, and with UploadID
	// the key a store keeps the file under. A store is sure to keep one of
	// up to profile.MaxPathLen bytes, and the parsers let no longer one
	// through.
	Path         string
	Pct          float64
	CoveredStmts int64
	TotalStmts   int64
	Blocks       []profile.Block
}

// TestOutcome is how a test case ended.
type TestOutcome string

const (
	TestPassed  TestOutcome = "passed"
	TestFailed  TestOutcome = "failed" // a JUnit <failure> or <error>
	TestSkipped TestOutcome = "skipped"
)

// TestRun is one part's test results for a commit: the latest JUnit upload
// of that (commit, part). Uploading the part again replaces its cases, the
// way a re-uploaded coverage part replaces its report. Test results stand
// apart from coverage: a commit may have either without the other.
type TestRun struct {
	// ID is assigned when the (commit, part) is first uploaded and stays
	// across replacements, as a commit report's does: runs are ordered by
	// it, so re-running an old commit's job does not make it its branch's
	// latest.
	ID        int64
	RepoID    int64
	CommitSHA string
	Branch    string
	PRID      string // empty when not a PR build
	Part      string
	// Cases counts the run's test cases; Failed and Skipped count those
	// that ended so. Kept on the run, so totals need no scan of the cases.
	Cases   int
	Failed  int
	Skipped int
	// UpdatedAt is the run's latest upload.
	UpdatedAt time.Time
}

// TestCase is one test case of a run.
type TestCase struct {
	Suite    string // the JUnit classname, or the enclosing suite's name
	Name     string
	Duration time.Duration
	Outcome  TestOutcome
	// Message is a failed case's failure message, clipped; empty for cases
	// that did not fail.
	Message string
}

// Count sets the run's case counts from its cases — the one place both
// store implementations take them from (ReplaceTestRun).
func (r *TestRun) Count(cases []TestCase) {
	r.Cases, r.Failed, r.Skipped = len(cases), 0, 0
	for _, c := range cases {
		switch c.Outcome {
		case TestFailed:
			r.Failed++
		case TestSkipped:
			r.Skipped++
		}
	}
}

// TestSnapshot is the test results of one commit, every part of it
// together (SlowestTests).
type TestSnapshot struct {
	CommitSHA string
	// UploadedAt is the commit's latest test-results upload.
	UploadedAt time.Time
	Parts      int
	Total      int
	Failed     int
	Skipped    int
	// Slowest are the commit's slowest cases across its parts, slowest
	// first.
	Slowest []TestCase
}

// Add counts a run of the snapshot's commit into its totals — the one place
// both store implementations take them from (SlowestTests).
func (s *TestSnapshot) Add(r *TestRun) {
	s.Parts++
	s.Total += r.Cases
	s.Failed += r.Failed
	s.Skipped += r.Skipped
	if r.UpdatedAt.After(s.UploadedAt) {
		s.UploadedAt = r.UpdatedAt
	}
}

// ClaimKind names what a tokenless claim admits. One workflow run of a
// fork PR may upload a part's coverage and its test results; each is
// claimed apart, so the second is not refused as a replay of the first.
type ClaimKind string

const (
	ClaimCoverage ClaimKind = "coverage"
	ClaimTests    ClaimKind = "tests"
)

// Store is the persistence interface used by the server.
type Store interface {
	CreateRepo(ctx context.Context, r *Repo) error
	// UpdateRepo replaces the stored row matching r.ID with r's fields —
	// except Visibility and VisibilityCheckedAt, which only
	// SetRepoVisibility writes: the upload path refreshes them
	// concurrently with settings saves, and a full-row save carrying a
	// stale value must not revert them.
	UpdateRepo(ctx context.Context, r *Repo) error
	// DeleteRepo removes a repo together with its uploads, per-file rows and
	// test results.
	// Raw profile blobs are not touched; callers clean those up first.
	DeleteRepo(ctx context.Context, id int64) error
	// SetRepoVisibility updates only the repo's cached forge visibility —
	// a narrow UPDATE, because it is written from the upload path and must
	// not clobber (or be clobbered by) a concurrent settings save. checkedAt
	// says when the answer was obtained and becomes VisibilityCheckedAt; a
	// write whose checkedAt is not newer than the stored stamp is skipped
	// silently (nil), so an answer from an in-flight forge ask cannot
	// overwrite a fresher one — e.g. a webhook-delivered flip.
	SetRepoVisibility(ctx context.Context, repoID int64, visibility string, checkedAt time.Time) error
	RepoByID(ctx context.Context, id int64) (*Repo, error)
	// RepoBySlug resolves a repo by its forge and slug. Slugs are unique
	// per forge, not globally: github.com/acme/api and gitlab.com/acme/api
	// are two repos.
	RepoBySlug(ctx context.Context, forge, slug string) (*Repo, error)
	RepoByToken(ctx context.Context, token string) (*Repo, error)
	ListRepos(ctx context.Context) ([]*Repo, error)
	// ListWorkspaceRepos lists the repos a workspace owns (Workspace.Owns):
	// on the forge, with the slug under the prefix — projects of nested
	// GitLab subgroups included. Ordered like ListRepos.
	ListWorkspaceRepos(ctx context.Context, forge, prefix string) ([]*Repo, error)
	// PublicRepoRefs returns the forge and slug of repos whose report
	// pages are effectively public (forge-reported public, "Public
	// reports" switch on), ordered by forge then slug and capped at
	// limit; limit <= 0 means all. Feeds the sitemap without hydrating
	// full rows on a crawler-facing endpoint.
	PublicRepoRefs(ctx context.Context, limit int) ([]RepoRef, error)

	CreateWorkspace(ctx context.Context, w *Workspace) error
	// UpdateWorkspace replaces the stored row matching w.ID with w's fields.
	UpdateWorkspace(ctx context.Context, w *Workspace) error
	// DeleteWorkspace removes the workspace and cascades: every repo on the
	// same forge whose slug sits under the workspace prefix is deleted too, taking its
	// uploads and coverage reports with it. Memberships cascade away with
	// the workspace row. Nothing is touched on the forge.
	DeleteWorkspace(ctx context.Context, id int64) error
	// WorkspaceByPrefix resolves a workspace by its forge and prefix.
	// Prefixes are unique per forge, not globally: the GitHub org "acme"
	// and the GitLab group "acme" are two tenants.
	WorkspaceByPrefix(ctx context.Context, forge, prefix string) (*Workspace, error)
	WorkspaceByToken(ctx context.Context, token string) (*Workspace, error)
	ListWorkspaces(ctx context.Context) ([]*Workspace, error)
	// RegisterWorkspace creates the workspace and makes userID its first
	// member — an owner — atomically: self-service registration must
	// never leave a workspace nobody can see or administer.
	RegisterWorkspace(ctx context.Context, w *Workspace, userID int64) error
	// SetWorkspaceGrant updates only the workspace's grant. Bitbucket and
	// GitLab rotate refresh tokens on every use, so the swap must be a
	// single narrow UPDATE that cannot clobber (or be clobbered by) a
	// concurrent full-row settings save. forge must be the workspace's
	// own; ErrNotFound otherwise, as for an unknown id.
	SetWorkspaceGrant(ctx context.Context, workspaceID int64, forge string, g Grant) error
	// SetGitHubAppBroken sets only the workspace's GitHub App broken flag,
	// and only while the workspace is still connected to installationID;
	// otherwise (disconnected, reconnected elsewhere) it does nothing.
	// Connection upkeep writes the flag from a read made before a slow
	// token mint, and a full-row write from that read would undo whatever
	// an owner changed meanwhile — a rotated upload token above all.
	SetGitHubAppBroken(ctx context.Context, workspaceID, installationID int64, broken bool) error
	// MarkWorkspaceGrantBroken sets only the broken flag of the workspace's
	// grant, and only while the grant stored is still account's and has a
	// refresh token; otherwise (disconnected meanwhile) it does nothing,
	// so marking a dead grant can never write a disconnected one back.
	MarkWorkspaceGrantBroken(ctx context.Context, workspaceID int64, forge, account string) error
	// WithGrantLock serializes refreshes of one workspace's Bitbucket or
	// GitLab grant across every server instance sharing the store, not
	// just within one process. Both forges rotate the refresh token on
	// every use, so two instances refreshing the same grant at once would
	// each invalidate the token the other just stored and drop the grant
	// — the one thing a rolling deploy, which briefly runs two instances,
	// must not do. fn re-reads the stored token through the passed
	// GrantTx (the freshest one, from whoever held the lock before it)
	// and persists the rotated one through it too; the lock is released
	// when fn returns. Locks on different workspaces never contend.
	WithGrantLock(ctx context.Context, workspaceID int64, fn func(ctx context.Context, tx GrantTx) error) error

	// SetUserMemberships replaces a user's workspace memberships with the
	// given set: memberships not listed are removed, listed ones are added
	// or have their role updated, so re-running it with the same set is a
	// no-op. Called at login to mirror the user's current forge membership
	// and role. A membership in a workspace that does not exist is
	// an error.
	SetUserMemberships(ctx context.Context, userID int64, memberships []Membership) error
	// ListWorkspacesForUser returns the workspaces the user is a member of,
	// ordered by forge, then prefix.
	ListWorkspacesForUser(ctx context.Context, userID int64) ([]*Workspace, error)
	// ListMembershipsForUser returns the user's memberships with their
	// roles, ordered by workspace ID.
	ListMembershipsForUser(ctx context.Context, userID int64) ([]Membership, error)

	// UpsertUser creates the user on first login or, when a row with the
	// same forge+ForgeUUID exists, refreshes its email, display name,
	// forge workspaces (owned ones included) and last-login time. ID, CreatedAt and LastLoginAt
	// are set on u.
	UpsertUser(ctx context.Context, u *User) error
	UserByID(ctx context.Context, id int64) (*User, error)
	ListUsers(ctx context.Context) ([]*User, error)
	// DeleteUser removes the user together with all their sessions, MCP
	// tokens and pending authorization codes.
	DeleteUser(ctx context.Context, id int64) error

	CreateSession(ctx context.Context, sess *Session) error
	// UserBySession resolves a session token hash to its user. Expired
	// sessions are treated as absent (ErrNotFound).
	UserBySession(ctx context.Context, tokenHash string) (*User, error)
	DeleteSession(ctx context.Context, tokenHash string) error

	// CreateOAuthCode stores an MCP sign-in's authorization code.
	CreateOAuthCode(ctx context.Context, c *OAuthCode) error
	// ConsumeOAuthCode deletes the code and returns it, so it is good for
	// one exchange. An expired or unknown code is ErrNotFound.
	ConsumeOAuthCode(ctx context.Context, codeHash string) (*OAuthCode, error)
	// CreateMCPToken stores an MCP access token, setting CreatedAt.
	CreateMCPToken(ctx context.Context, t *MCPToken) error
	// UserByMCPToken resolves an MCP access token hash to its user.
	// Expired tokens are treated as absent (ErrNotFound).
	UserByMCPToken(ctx context.Context, tokenHash string) (*User, error)

	// CreateUpload persists the upload and its per-file rows atomically,
	// setting u.ID and u.CreatedAt.
	CreateUpload(ctx context.Context, u *Upload, files []*UploadFile) error
	Upload(ctx context.Context, id int64) (*Upload, error)
	// ListUploads returns uploads newest first, skipping the newest offset
	// of them; limit <= 0 means all the rest. An offset past the oldest
	// upload is an empty list, and a negative one is an error.
	ListUploads(ctx context.Context, repoID int64, offset, limit int) ([]*Upload, error)
	// ListBranchUploads is ListUploads restricted to one branch.
	ListBranchUploads(ctx context.Context, repoID int64, branch string, offset, limit int) ([]*Upload, error)
	// RecentBranches returns the distinct branches of the repo's newest
	// scan uploads, sorted — the repo page's branch selector, which needs
	// the names and nothing else of those rows.
	RecentBranches(ctx context.Context, repoID int64, scan int) ([]string, error)
	// LatestPassedUpload returns the newest gate-passing, non-PR upload on
	// a branch, or ErrNotFound: the upload-granularity baseline
	// (core.UploadBaseline). beforeID > 0 keeps only uploads older than
	// it; a non-empty excludeCommit skips that commit's uploads.
	LatestPassedUpload(ctx context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*Upload, error)
	// UploadFiles returns an upload's files ordered by path; an upload
	// without per-file data, or no such upload, yields an empty list.
	UploadFiles(ctx context.Context, uploadID int64) ([]*UploadFile, error)
	// UploadFile returns one file of an upload by its profile path, or
	// ErrNotFound — the source view's read, which needs a single file of
	// uploads that may carry thousands.
	UploadFile(ctx context.Context, uploadID int64, path string) (*UploadFile, error)
	// LatestUploadsPerPart returns the most recent upload for each distinct
	// part of a commit — the set the merged report is computed from. A
	// re-uploaded part supersedes its earlier uploads here.
	LatestUploadsPerPart(ctx context.Context, repoID int64, commitSHA string) ([]*Upload, error)
	// ReportUploads returns every upload a commit's merged report is built
	// from: LatestUploadsPerPart, and the uploads of earlier commits its
	// report carries forward (CommitReport.CarriedUploadIDs) — told apart
	// by their CommitSHA, which is not commitSHA. Ordered by id.
	ReportUploads(ctx context.Context, repoID int64, commitSHA string) ([]*Upload, error)
	// WithCommitReportTx serializes the recompute of one commit's merged
	// report against concurrent uploads of the same commit and runs fn's
	// reads and upsert as one atomic, locked unit — so a slow recompute can
	// neither interleave with nor clobber a newer one and drop a part. fn
	// must route all its store access through the passed CommitTx. Locks on
	// different commits never contend.
	WithCommitReportTx(ctx context.Context, repoID int64, commitSHA string, fn func(ctx context.Context, tx CommitTx) error) error
	// UpsertCommitReport creates or replaces the merged report for
	// (repo, commit), setting cr.ID, cr.CreatedAt and cr.UpdatedAt. The
	// first-seen creation time is preserved across recomputes.
	UpsertCommitReport(ctx context.Context, cr *CommitReport) error
	// CommitReport returns the merged report for a commit, or ErrNotFound.
	CommitReport(ctx context.Context, repoID int64, commitSHA string) (*CommitReport, error)
	// LatestPassedCommitReport returns the most recent gate-passing merged
	// report on a branch, skipping excludeCommit (the commit being uploaded,
	// whose own in-progress report must not serve as its baseline) and, when
	// beforeID > 0, every report no older than it — report ids are assigned
	// once per commit, so they order commits by when each was first seen. Used as
	// the delta and gate-drop baseline; PR-build reports are excluded — the
	// baseline is always the branch's own history, never a PR that happens
	// to carry the branch's name.
	LatestPassedCommitReport(ctx context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*CommitReport, error)
	// CarrySources returns, for each of parts, the upload that last
	// measured it in branch's history before commitSHA — the history a
	// commit's carried-forward parts come from. The history is the newest
	// depth merged reports on branch first seen before commitSHA's (every
	// report when it has none yet), whatever their verdict; as in
	// ListBranchCommitReports, PR-build reports count on any branch but the
	// repo's default one. Each part comes from the newest of them that has
	// it: its own latest upload of the part, else the one it carried
	// forward. A part none has is absent; the order is unspecified.
	CarrySources(ctx context.Context, repoID int64, branch, commitSHA string, parts []string, depth int) ([]*Upload, error)
	// ListBranchCommitReports returns merged reports on a branch newest
	// first; limit <= 0 means all. Feeds the coverage trend. On the repo's
	// default branch PR-build reports are left out — a PR can only reach
	// the default branch's name from a fork (a fork's "main"), and it must
	// not stand in for the repo's own branch; on any other branch a PR's
	// builds are the branch's own history and stay.
	ListBranchCommitReports(ctx context.Context, repoID int64, branch string, limit int) ([]*CommitReport, error)
	// DefaultBranchReports is ListBranchCommitReports on each repo's own
	// default branch, for many repos in one read: up to limit reports per
	// repo, newest first, keyed by repo id (repos without reports are
	// absent). It feeds the dashboard's rows, which read neither diff
	// coverage nor any other branch, so DiffCoverage is left unloaded.
	DefaultBranchReports(ctx context.Context, repoIDs []int64, limit int) (map[int64][]*CommitReport, error)
	// DefaultBranchStandings is each repo's standing at each of the moments
	// at, which ascend: its newest report on its own default branch first
	// seen at or before the moment (created_at), by the same rule as
	// DefaultBranchReports. Keyed by repo id, each slice lines up with at,
	// nil where the repo had no report yet; a repo with none by the last
	// moment is absent. A report carries the totals it has now, re-uploads
	// included. DiffCoverage is left unloaded.
	DefaultBranchStandings(ctx context.Context, repoIDs []int64, at []time.Time) (map[int64][]*CommitReport, error)
	// ClaimPush asks to push the forge surfaces of a commit's merged report
	// at version (the triggering upload's id). One push per commit runs at
	// a time, so a slow older push can never land after a newer one, and
	// none holds a database connection while it talks to the forge: the
	// claim is a lease on the commit's report row, good for lease.
	//
	// PushClaimed: the caller pushes, then calls FinishPush with the
	// returned lease. PushQueued: another push holds the lease, and its
	// FinishPush will see this upload as newer than what it pushed.
	// PushSuperseded: there is no report, or a newer version has already
	// been pushed. An expired lease counts as free, so a push that died
	// (its task gone mid-request) blocks the commit for lease at most.
	ClaimPush(ctx context.Context, repoID int64, commitSHA string, version int64, lease time.Duration) (PushClaim, time.Time, error)
	// FinishPush releases the lease ClaimPush returned, unless it lapsed
	// and was claimed by another push. pushed says the build status reached
	// the forge: only then is version recorded (it only ever rises), so a
	// failed push leaves it for a later part to retry. again reports that
	// the caller still held the lease and the commit has an upload newer
	// than version — one that queued, or is still on its way — so the
	// caller should push the commit's newest state.
	FinishPush(ctx context.Context, repoID int64, commitSHA string, version int64, lease time.Time, pushed bool) (again bool, err error)
	// CommitParts returns the distinct part names uploaded for a commit —
	// a cheap read (no blocks/diff) for the per-commit parts cap.
	CommitParts(ctx context.Context, repoID int64, commitSHA string) ([]string, error)
	// PartFiles reads the files of every given upload in one go, in no
	// particular order — the parts of a commit, which the repo page's files
	// card merges the way the recompute does (CommitTx.PartFiles).
	PartFiles(ctx context.Context, uploadIDs []int64) ([]*UploadFile, error)

	// ReplaceTestRun stores run's test results with cases, replacing those
	// of an earlier upload of the same (repo, commit, part): the latest
	// upload wins, as for coverage parts. run.Cases, Failed and Skipped are
	// counted from cases. A replaced run keeps its ID, and a run the repo's
	// default branch built (no PR) stays on that branch when another branch
	// or a PR uploads the same commit's part, as merged reports do
	// (core.Pipeline.Recompute). Sets run.ID, Branch, PRID and UpdatedAt
	// from the stored row.
	ReplaceTestRun(ctx context.Context, run *TestRun, cases []TestCase) error
	// SlowestTests returns the test results of the latest commit on branch
	// that has any — the commit of the branch's newest run, runs ordered
	// by when each (commit, part) was first uploaded — with every part of
	// the commit together and its limit slowest cases, slowest first (ties
	// by suite, then name); limit <= 0 means all. As in
	// ListBranchCommitReports, PR-build runs are left out on the repo's
	// default branch. ErrNotFound when the branch has no test results.
	SlowestTests(ctx context.Context, repoID int64, branch string, limit int) (*TestSnapshot, error)
	// CommitTestParts returns the parts a commit has test results for, in
	// no particular order — the parts cap needs a count and a membership
	// test, not the runs.
	CommitTestParts(ctx context.Context, repoID int64, commitSHA string) ([]string, error)

	// ClaimTokenlessUpload records that the (workflow run, attempt, part)
	// triple has been accepted for a tokenless upload of kind and reports
	// whether this call won the claim. One accept per triple and kind: a
	// replay of an already-claimed one returns false and the upload is
	// refused. Concurrent claims of the same one must resolve to exactly
	// one winner.
	ClaimTokenlessUpload(ctx context.Context, repoID int64, kind ClaimKind, runID, runAttempt int64, part string) (bool, error)
	// ReleaseTokenlessUpload forgets a claim whose upload then failed to
	// land, so the CI job's retry is not locked out by its own failure.
	ReleaseTokenlessUpload(ctx context.Context, repoID int64, kind ClaimKind, runID, runAttempt int64, part string) error
}

// PushClaim is what ClaimPush decided.
type PushClaim int

const (
	// PushSuperseded: nothing to push — no report, or a newer version
	// already reached the forge.
	PushSuperseded PushClaim = iota
	// PushClaimed: the caller holds the lease and pushes.
	PushClaimed
	// PushQueued: another push holds the lease and goes round again.
	PushQueued
)

// CommitTx is the store access available inside WithCommitReportTx. On
// Postgres every call runs on the one locked transaction, so the recompute's
// reads and its upsert are consistent and cannot deadlock on a second pooled
// connection.
type CommitTx interface {
	LatestUploadsPerPart(ctx context.Context, repoID int64, commitSHA string) ([]*Upload, error)
	ReportUploads(ctx context.Context, repoID int64, commitSHA string) ([]*Upload, error)
	// PartFiles reads the files of every given upload in one go — the
	// parts a multi-part recompute merges. The order is unspecified: the
	// merge keys blocks by path and position, so it needs none.
	PartFiles(ctx context.Context, uploadIDs []int64) ([]*UploadFile, error)
	LatestPassedCommitReport(ctx context.Context, repoID int64, branch string, beforeID int64, excludeCommit string) (*CommitReport, error)
	CarrySources(ctx context.Context, repoID int64, branch, commitSHA string, parts []string, depth int) ([]*Upload, error)
	// BranchBuild returns the id of the commit's newest upload on branch
	// that is not a PR build — branch's own build of it — or 0 when branch
	// never built it.
	BranchBuild(ctx context.Context, repoID int64, commitSHA, branch string) (int64, error)
	UpsertCommitReport(ctx context.Context, cr *CommitReport) error
}

// GrantTx is the store access available inside WithGrantLock. On Postgres
// every call runs on the one locked transaction, for the same reason as
// CommitTx: a refresh that held the lock on one pooled connection and
// reached for a second to read or persist the token would deadlock the
// pool under enough simultaneous cold-cache uploads of one workspace.
type GrantTx interface {
	WorkspaceByPrefix(ctx context.Context, forge, prefix string) (*Workspace, error)
	SetWorkspaceGrant(ctx context.Context, workspaceID int64, forge string, g Grant) error
}
