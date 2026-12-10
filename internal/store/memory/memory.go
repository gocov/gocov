// Package memory provides an in-memory store.Store for tests and the
// gocov-preview harness.
package memory

import (
	"cmp"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gocov/gocov/internal/store"
	"github.com/gocov/gocov/internal/text"
)

// Store is an in-memory implementation of store.Store. Safe for concurrent use.
type Store struct {
	mu         sync.Mutex
	repoSeq    int64
	upSeq      int64
	wsSeq      int64
	userSeq    int64
	crSeq      int64
	testSeq    int64
	repos      map[int64]*store.Repo
	uploads    map[int64]*store.Upload
	files      map[int64][]*store.UploadFile // keyed by upload ID
	reports    map[int64]*store.CommitReport // merged reports, keyed by report ID
	crLocks    map[string]*sync.Mutex        // per-commit recompute locks
	grantLocks map[int64]*sync.Mutex         // per-workspace grant-refresh locks
	crLease    map[string]time.Time          // per-commit push lease expiry, keyed by commitKey
	crStatus   map[string]int64              // last pushed status version, keyed by commitKey
	workspaces map[int64]*store.Workspace
	users      map[int64]*store.User
	sessions   map[string]*store.Session      // keyed by token hash
	oauthCodes map[string]*store.OAuthCode    // keyed by code hash
	mcpTokens  map[string]*store.MCPToken     // keyed by token hash
	members    map[int64]map[int64]store.Role // userID -> workspace ID -> role
	tokenless  map[string]bool                // accepted tokenless (repo, kind, run, attempt, part) claims
	testRuns   map[int64]*store.TestRun       // keyed by run ID
	testCases  map[int64][]store.TestCase     // keyed by run ID
}

// New returns an empty in-memory store.
func New() *Store {
	return &Store{
		repos:      map[int64]*store.Repo{},
		uploads:    map[int64]*store.Upload{},
		files:      map[int64][]*store.UploadFile{},
		reports:    map[int64]*store.CommitReport{},
		crLocks:    map[string]*sync.Mutex{},
		grantLocks: map[int64]*sync.Mutex{},
		crLease:    map[string]time.Time{},
		crStatus:   map[string]int64{},
		workspaces: map[int64]*store.Workspace{},
		users:      map[int64]*store.User{},
		sessions:   map[string]*store.Session{},
		oauthCodes: map[string]*store.OAuthCode{},
		mcpTokens:  map[string]*store.MCPToken{},
		members:    map[int64]map[int64]store.Role{},
		tokenless:  map[string]bool{},
		testRuns:   map[int64]*store.TestRun{},
		testCases:  map[int64][]store.TestCase{},
	}
}

// refuse fails a call that was handed a string Postgres would not take:
// one with a NUL byte, or that is not UTF-8 (text.Storable). Postgres
// refuses such a value whether it is to be kept or only compared, so
// every method that takes text, as an argument or inside a row, starts
// here, and a lookup with it is an error rather than "not found". Without
// this a handler test passes on a request production answers with a 500.
//
// It is stricter than Postgres in the two corners where Postgres does not
// see the string as text: what is kept as JSON (an upload's provenance, a
// user's forge workspaces) is taken there with U+FFFD in place of bytes
// that are not UTF-8, though not with a NUL, and a grant's refresh token
// is sealed before it is kept.
//
// The error does not repeat the string, which no store's may (the contract
// suite's UnstorableTextIsRefused).
func refuse(args ...any) error {
	if text.Unstorable(args) {
		return errors.New("memory: a string that is not text a database holds: a NUL byte, or not UTF-8")
	}
	return nil
}

// find returns a value of m that keep admits, or nil. Every lookup here is
// by a column Postgres keeps unique, so at most one value can match and
// the map's iteration order does not matter. Callers hold s.mu.
func find[K comparable, V any](m map[K]*V, keep func(*V) bool) *V {
	for _, v := range m {
		if keep(v) {
			return v
		}
	}
	return nil
}

// atMost applies the limit convention of every list query: a positive limit
// caps the result and anything else means all of it.
func atMost[S ~[]E, E any](s S, limit int) S {
	if limit > 0 {
		return s[:min(len(s), limit)]
	}
	return s
}

// mutexFor hands out the mutex under key, creating it on first use so a
// commit or workspace that has never been locked needs no registration.
func (s *Store) mutexFor[K comparable](locks map[K]*sync.Mutex, key K) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := locks[key]
	if m == nil {
		m = new(sync.Mutex)
		locks[key] = m
	}
	return m
}

// The listing orders, matching postgres's ORDER BY forge, slug|prefix.
func byForgeSlug(a, b *store.Repo) int {
	return cmp.Or(cmp.Compare(a.Forge, b.Forge), cmp.Compare(a.Slug, b.Slug))
}

func byForgePrefix(a, b *store.Workspace) int {
	return cmp.Or(cmp.Compare(a.Forge, b.Forge), cmp.Compare(a.Prefix, b.Prefix))
}

// commitKey keys the per-commit maps (recompute locks, push leases, pushed
// versions) the same way.
func commitKey(repoID int64, commitSHA string) string {
	return fmt.Sprintf("%d:%s", repoID, commitSHA)
}

// copyGate deep-copies a judged gate, so a stored row never shares its
// thresholds with the caller's.
func copyGate(g *store.Gate) *store.Gate {
	if g == nil {
		return nil
	}
	cp := store.Gate{}
	for _, f := range []struct {
		dst **float64
		src *float64
	}{
		{&cp.MinCoverage, g.MinCoverage}, {&cp.MinDiffCoverage, g.MinDiffCoverage}, {&cp.MaxCoverageDrop, g.MaxCoverageDrop},
	} {
		if f.src != nil {
			*f.dst = new(*f.src)
		}
	}
	return &cp
}
