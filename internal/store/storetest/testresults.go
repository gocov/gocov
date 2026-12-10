package storetest

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/store"
)

// TestResults: a (commit, part) keeps one run, its latest upload; a
// branch's latest tested commit is the one of its newest run by first
// upload, merged across parts, its cases slowest first; the default branch
// leaves PR builds out and keeps a commit it built.
func testResults(t *testing.T, newStore func(*testing.T) store.Store) {
	st := newStore(t)
	ctx := t.Context()

	repo := &store.Repo{Forge: "github", Slug: "acme/widgets", Token: "tok", DefaultBranch: "main"}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	ms := time.Millisecond
	replace := func(commit, branch, prID, part string, cases ...store.TestCase) *store.TestRun {
		t.Helper()
		run := &store.TestRun{RepoID: repo.ID, CommitSHA: commit, Branch: branch, PRID: prID, Part: part}
		if err := st.ReplaceTestRun(ctx, run, cases); err != nil {
			t.Fatal(err)
		}
		// Timestamps must not tie between writes.
		time.Sleep(2 * ms)
		return run
	}
	slowest := func(branch string, limit int) *store.TestSnapshot {
		t.Helper()
		snap, err := st.SlowestTests(ctx, repo.ID, branch, limit)
		if err != nil {
			t.Fatalf("SlowestTests(%s): %v", branch, err)
		}
		return snap
	}
	names := func(snap *store.TestSnapshot) []string {
		var out []string
		for _, c := range snap.Slowest {
			out = append(out, c.Suite+"."+c.Name)
		}
		return out
	}

	if _, err := st.SlowestTests(ctx, repo.ID, "main", 10); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SlowestTests with no results = %v, want ErrNotFound", err)
	}

	unit := replace("c1", "main", "", "unit",
		store.TestCase{Suite: "a", Name: "x", Duration: 3 * time.Second, Outcome: store.TestPassed},
		store.TestCase{Suite: "a", Name: "y", Duration: 1500 * time.Microsecond, Outcome: store.TestPassed},
		store.TestCase{Suite: "b", Name: "z", Duration: 2 * time.Second, Outcome: store.TestFailed, Message: "boom"},
		store.TestCase{Suite: "b", Name: "skip", Outcome: store.TestSkipped},
	)
	if unit.ID == 0 || unit.UpdatedAt.IsZero() || unit.Cases != 4 || unit.Failed != 1 || unit.Skipped != 1 {
		t.Fatalf("stored run = %+v, want an id, an upload time and 4 cases (1 failed, 1 skipped)", unit)
	}
	got := slowest("main", 2)
	want := &store.TestSnapshot{CommitSHA: "c1", UploadedAt: unit.UpdatedAt, Parts: 1, Total: 4, Failed: 1, Skipped: 1,
		Slowest: []store.TestCase{
			{Suite: "a", Name: "x", Duration: 3 * time.Second, Outcome: store.TestPassed},
			{Suite: "b", Name: "z", Duration: 2 * time.Second, Outcome: store.TestFailed, Message: "boom"},
		}}
	if !got.UploadedAt.Equal(want.UploadedAt) {
		t.Errorf("UploadedAt = %v, want the run's %v", got.UploadedAt, want.UploadedAt)
	}
	got.UploadedAt = want.UploadedAt
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SlowestTests(main, 2) =\n%+v\nwant\n%+v", got, want)
	}
	// Durations keep their microseconds; limit <= 0 is every case.
	if all := slowest("main", 0); len(all.Slowest) != 4 || all.Slowest[2].Duration != 1500*time.Microsecond {
		t.Errorf("SlowestTests(main, 0) = %+v, want 4 cases, the third 1.5ms", all.Slowest)
	}

	// Another part of the commit merges in, ties ordered by suite then name.
	replace("c1", "main", "", "e2e",
		store.TestCase{Suite: "e2e", Name: "checkout", Duration: 5 * time.Second, Outcome: store.TestPassed},
		store.TestCase{Suite: "a", Name: "w", Duration: 2 * time.Second, Outcome: store.TestPassed},
	)
	got = slowest("main", 0)
	if wantNames := []string{"e2e.checkout", "a.x", "a.w", "b.z", "a.y", "b.skip"}; !slices.Equal(names(got), wantNames) {
		t.Errorf("merged parts = %v, want %v", names(got), wantNames)
	}
	if got.Parts != 2 || got.Total != 6 {
		t.Errorf("merged parts = %d parts, %d cases; want 2 and 6", got.Parts, got.Total)
	}
	parts, err := st.CommitTestParts(ctx, repo.ID, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Sort(parts); !slices.Equal(parts, []string{"e2e", "unit"}) {
		t.Errorf("CommitTestParts(c1) = %v, want [e2e unit]", parts)
	}
	if parts, err := st.CommitTestParts(ctx, repo.ID, "nope"); err != nil || len(parts) != 0 {
		t.Errorf("CommitTestParts of an untested commit = %v (%v), want none", parts, err)
	}

	// Uploading a part again replaces its cases and keeps its run.
	again := replace("c1", "main", "", "unit",
		store.TestCase{Suite: "a", Name: "x", Duration: 4 * time.Second, Outcome: store.TestFailed, Message: "slow"},
	)
	if again.ID != unit.ID || !again.UpdatedAt.After(unit.UpdatedAt) {
		t.Errorf("replaced run = id %d updated %v; want id %d, updated after %v", again.ID, again.UpdatedAt, unit.ID, unit.UpdatedAt)
	}
	got = slowest("main", 0)
	if wantNames := []string{"e2e.checkout", "a.x", "a.w"}; !slices.Equal(names(got), wantNames) || got.Total != 3 || got.Failed != 1 {
		t.Errorf("after replacing a part = %v (%d cases, %d failed), want %v (3 cases, 1 failed)", names(got), got.Total, got.Failed, wantNames)
	}

	// A newer commit is the branch's latest; re-running an older one's job
	// does not take that back.
	replace("c2", "main", "", "unit", store.TestCase{Suite: "a", Name: "x", Duration: time.Second, Outcome: store.TestPassed})
	replace("c1", "main", "", "unit", store.TestCase{Suite: "a", Name: "x", Duration: time.Second, Outcome: store.TestPassed})
	if got := slowest("main", 1); got.CommitSHA != "c2" {
		t.Errorf("latest after re-running c1 = %s, want c2", got.CommitSHA)
	}

	// The default branch leaves PR builds out — a fork's "main" — while on
	// a feature branch its PR's builds are its history.
	replace("c3", "main", "42", "unit", store.TestCase{Suite: "fork", Name: "x", Duration: time.Hour, Outcome: store.TestPassed})
	replace("f1", "feat", "7", "unit", store.TestCase{Suite: "feat", Name: "x", Duration: time.Second, Outcome: store.TestPassed})
	if got := slowest("main", 1); got.CommitSHA != "c2" {
		t.Errorf("latest on main with a PR build = %s, want c2", got.CommitSHA)
	}
	if got := slowest("feat", 1); got.CommitSHA != "f1" {
		t.Errorf("latest on feat = %s, want f1", got.CommitSHA)
	}

	// A commit the default branch built stays there when a PR uploads it
	// again; one first seen on a PR moves to the default branch once
	// built there.
	if run := replace("c2", "feat", "9", "unit"); run.Branch != "main" || run.PRID != "" {
		t.Errorf("default-branch run re-uploaded from a PR = %s/%q, want main/\"\"", run.Branch, run.PRID)
	}
	if run := replace("f1", "main", "", "unit"); run.Branch != "main" || run.PRID != "" {
		t.Errorf("PR run built on the default branch = %s/%q, want main/\"\"", run.Branch, run.PRID)
	}
	if _, err := st.SlowestTests(ctx, repo.ID, "nope", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SlowestTests on an untested branch = %v, want ErrNotFound", err)
	}

	// Deleting the repo takes its test results with it.
	if err := st.DeleteRepo(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SlowestTests(ctx, repo.ID, "main", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SlowestTests after DeleteRepo = %v, want ErrNotFound", err)
	}
}
