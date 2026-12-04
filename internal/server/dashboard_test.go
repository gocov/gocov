package server

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

// TestAPIDashboardNeedsAttention seeds a workspace with a failing gate, a
// stale feed and a gated-but-unwatched repo, then checks the rollups one
// repo cannot show: every needs-attention cause with the numbers behind
// it, the stale count and the statement-weighted workspace coverage.
func TestAPIDashboardNeedsAttention(t *testing.T) {
	f := newFixture(t, nil) // acme/widgets exists but has no reports
	report := func(slug string, min *float64, pct float64, failed bool, age time.Duration) {
		repo := &store.Repo{Forge: "bitbucket", Slug: slug, Token: slug, DefaultBranch: "main"}
		if min != nil {
			repo.Gate = store.Gate{MinCoverage: min}
		}
		if err := f.store.CreateRepo(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
		if err := f.store.UpsertCommitReport(t.Context(), &store.CommitReport{
			RepoID: repo.ID, CommitSHA: slug + "-c1", Branch: "main",
			TotalPct: pct, CoveredStmts: int64(pct), TotalStmts: 100,
			GateFailed: failed, CreatedAt: time.Now().Add(-age),
		}); err != nil {
			t.Fatal(err)
		}
	}
	min60 := 60.0
	report("acme/importer", &min60, 40, true, time.Hour)      // failing gate
	report("acme/mobile", &min60, 80, false, 20*24*time.Hour) // passing but stale
	report("acme/android", nil, 70, false, time.Hour)         // no gate

	got := decodeJSON[dashboardDTO](t, get(f, "/api/ui/dashboard"))
	byCause := map[string]attentionDTO{}
	for _, item := range got.Attention {
		byCause[item.Kind] = item
	}
	// android has no gate, and that is a choice, not an event: it stays out
	// of the list (the table's row and the No gate filter carry it).
	if len(got.Attention) != 2 || len(byCause) != 2 {
		t.Fatalf("attention = %+v, want exactly the failing and the stale notice", got.Attention)
	}
	if item := byCause["failing"]; item.Name != "importer" || item.MinCoverage == nil || *item.MinCoverage != 60 {
		t.Errorf("failing notice = %+v, want importer against its 60%% minimum", item)
	}
	if item := byCause["stale"]; item.Name != "mobile" || item.StaleDays == nil || *item.StaleDays != 20 {
		t.Errorf("stale notice = %+v, want mobile at 20 days", item)
	}
	// Most severe first, so the list reads top-down.
	if got.Attention[0].Kind != "failing" || got.Attention[1].Kind != "stale" {
		t.Errorf("attention order = %q, want failing before stale",
			[]string{got.Attention[0].Kind, got.Attention[1].Kind})
	}
	stale := 0
	for _, row := range got.Repos {
		if row.Stale {
			stale++
		}
	}
	if stale != 1 {
		t.Errorf("stale rows = %d, want 1", stale)
	}
	// Statement-weighted across the three repos that reported: (40+80+70)/300.
	if got.Stats.Coverage == nil || math.Abs(*got.Stats.Coverage-63.333) > 0.01 {
		t.Errorf("workspace coverage = %v, want the statement-weighted 63.3%%", got.Stats.Coverage)
	}
}

// workspaceDelta compares like for like: the repos that had a report then,
// then and now. A large, thinly tested repo that joined since would drag
// the figure down, but not the delta — it is counted aside.
func TestWorkspaceDelta(t *testing.T) {
	report := func(covered, total int64) *store.CommitReport {
		return &store.CommitReport{CoveredStmts: covered, TotalStmts: total}
	}
	for _, tc := range []struct {
		name      string
		standings map[int64][]*store.CommitReport // then, now
		want      *float64
		wantNewer int
	}{
		{"no repo reported then", map[int64][]*store.CommitReport{
			1: {nil, report(60, 100)},
			2: {nil, report(80, 200)},
		}, nil, 2},
		// Then (50+80)/300 = 43.33%, now on the same repos (60+80)/300 =
		// 46.67%; legacy joined since.
		{"like for like", map[int64][]*store.CommitReport{
			1: {report(50, 100), report(60, 100)},
			2: {report(80, 200), report(80, 200)},
			3: {nil, report(10, 1000)},
		}, new(10.0 / 3), 1},
		{"no statements then", map[int64][]*store.CommitReport{
			1: {nil, report(60, 100)},
			2: {report(0, 0), report(0, 0)},
		}, nil, 1},
	} {
		got, newer := workspaceDelta(tc.standings)
		if (got == nil) != (tc.want == nil) || got != nil && math.Abs(*got-*tc.want) > 1e-9 || newer != tc.wantNewer {
			t.Errorf("%s: delta, newer = %v, %d; want %v, %d", tc.name, got, newer, tc.want, tc.wantNewer)
		}
	}
}

// The chart's days end at UTC midnights: the day 30 days back, every day
// since, and today, whatever the server's own zone.
func TestTrendDays(t *testing.T) {
	now := time.Date(2026, 12, 4, 23, 30, 0, 0, time.FixedZone("UTC-5", -5*3600)) // 5 December, 04:30 UTC
	days := trendDays(now)
	if len(days) != dashDeltaDays+1 {
		t.Fatalf("days = %d, want %d", len(days), dashDeltaDays+1)
	}
	if first, last := days[0], days[len(days)-1]; !first.Equal(time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)) ||
		!last.Equal(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("days run %v to %v, want the ends of 5 November and 5 December", first, last)
	}
	for i := 1; i < len(days); i++ {
		if d := days[i].Sub(days[i-1]); d != 24*time.Hour {
			t.Fatalf("days %d and %d are %v apart", i-1, i, d)
		}
	}
}

// The chart is the figure day by day: every repo's standing at each day's
// end, a repo counted from the day its first report lands, and named there.
func TestWorkspaceTrend(t *testing.T) {
	days := []time.Time{ // the ends of 4 to 7 November
		time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC),
	}
	report := func(covered, total int64) *store.CommitReport {
		return &store.CommitReport{CoveredStmts: covered, TotalStmts: total}
	}
	before, after := report(50, 100), report(60, 100)
	api := []*store.CommitReport{before, before, after, after}
	billing := []*store.CommitReport{nil, nil, report(80, 200), report(80, 200)}
	names := map[int64]string{1: "api", 2: "billing"}

	type point struct {
		date     string
		coverage float64
		joined   []string
	}
	check := func(name string, got []dashPointDTO, want []point) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: points = %+v, want %d", name, got, len(want))
		}
		for i, w := range want {
			if p := got[i]; p.Date != w.date || math.Abs(p.Coverage-w.coverage) > 1e-9 || !slices.Equal(p.Joined, w.joined) {
				t.Errorf("%s: point %d = %+v, want %s at %.2f%%, joined %v", name, i, p, w.date, w.coverage, w.joined)
			}
		}
	}
	check("both", workspaceTrend(map[int64][]*store.CommitReport{1: api, 2: billing}, names, days), []point{
		{"2026-11-04", 50, []string{}},
		{"2026-11-05", 50, []string{}},
		{"2026-11-06", 140.0 / 3, []string{"billing"}}, // (60+80)/300
		{"2026-11-07", 140.0 / 3, []string{}},
	})
	// Nothing reported by the first day: the chart starts on the first day
	// there is a figure, and names nobody there.
	check("billing alone", workspaceTrend(map[int64][]*store.CommitReport{2: billing}, names, days), []point{
		{"2026-11-06", 40, []string{}},
		{"2026-11-07", 40, []string{}},
	})
}

// The dashboard compares each repo's newest report with the one it had 30
// days ago, and the figure itself keeps counting every repo.
func TestAPIDashboardCoverageDelta(t *testing.T) {
	f := newFixture(t, nil) // acme/widgets exists but has no reports
	ids := map[string]int64{}
	for _, slug := range []string{"acme/api", "acme/billing", "acme/legacy"} {
		repo := &store.Repo{Forge: "bitbucket", Slug: slug, Token: slug, DefaultBranch: "main"}
		if err := f.store.CreateRepo(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
		ids[slug] = repo.ID
	}
	const day = 24 * time.Hour
	// Oldest first, as uploads arrive: ids rise with time.
	for i, r := range []struct {
		slug           string
		covered, total int64
		age            time.Duration
	}{
		{"acme/api", 50, 100, 40 * day},
		{"acme/billing", 80, 200, 35 * day},
		{"acme/legacy", 10, 1000, 5 * day},
		{"acme/api", 60, 100, 2 * day},
	} {
		if err := f.store.UpsertCommitReport(t.Context(), &store.CommitReport{
			RepoID: ids[r.slug], CommitSHA: fmt.Sprintf("c%d", i), Branch: "main",
			TotalPct: profile.Percent(r.covered, r.total), CoveredStmts: r.covered, TotalStmts: r.total,
			CreatedAt: time.Now().Add(-r.age),
		}); err != nil {
			t.Fatal(err)
		}
	}

	dash := decodeJSON[dashboardDTO](t, get(f, "/api/ui/dashboard"))
	got := dash.Stats
	if got.CoverageDelta == nil || math.Abs(*got.CoverageDelta-3.333) > 0.01 || got.DeltaNewer != 1 || got.DeltaDays != 30 {
		t.Errorf("stats = %+v, want +3.33 on api and billing over 30 days, legacy counted aside", got)
	}
	// 150/1300 across all three.
	if got.Coverage == nil || math.Abs(*got.Coverage-11.538) > 0.01 {
		t.Errorf("coverage = %v, want 11.54%% across all three", got.Coverage)
	}

	// The chart runs from api and billing's standing 30 days ago, (50+80)/300,
	// to the figure, and names legacy on the day it arrived.
	trend := dash.Trend
	if len(trend) != 31 {
		t.Fatalf("trend = %d points, want 31", len(trend))
	}
	if first, last := trend[0], trend[len(trend)-1]; math.Abs(first.Coverage-43.333) > 0.01 || math.Abs(last.Coverage-*got.Coverage) > 1e-9 {
		t.Errorf("trend runs %.3f%% to %.3f%%, want 43.333%% to the figure", first.Coverage, last.Coverage)
	}
	arrived := time.Now().Add(-5 * day).UTC().Format(time.DateOnly)
	if i := slices.IndexFunc(trend, func(p dashPointDTO) bool { return len(p.Joined) > 0 }); i < 0 || trend[i].Date != arrived || !slices.Equal(trend[i].Joined, []string{"legacy"}) {
		t.Errorf("trend = %+v, want legacy named on %s", trend, arrived)
	}
}

// A commit uploaded again weeks after its first upload (a smoke job that
// re-uploads the same commit on every deploy) is fresh: the row's last
// upload and its staleness follow the newest upload, not the commit's first.
func TestAPIDashboardReuploadIsNotStale(t *testing.T) {
	f := newFixture(t, nil)
	upload := func(firstSeen time.Time) {
		if err := f.store.UpsertCommitReport(t.Context(), &store.CommitReport{
			RepoID: f.repo.ID, CommitSHA: "c1", Branch: "main",
			TotalPct: 80, CoveredStmts: 80, TotalStmts: 100, CreatedAt: firstSeen,
		}); err != nil {
			t.Fatal(err)
		}
	}
	upload(time.Now().Add(-20 * 24 * time.Hour)) // the commit's first upload
	upload(time.Time{})                          // the same commit, uploaded again now

	got := decodeJSON[dashboardDTO](t, get(f, "/api/ui/dashboard"))
	if len(got.Attention) != 0 {
		t.Errorf("attention = %+v, want no stale notice after the re-upload", got.Attention)
	}
	if len(got.Repos) != 1 {
		t.Fatalf("repos = %+v, want the fixture's one", got.Repos)
	}
	if at := got.Repos[0].UploadedAt; at == nil || time.Since(*at) > time.Hour {
		t.Errorf("uploaded_at = %v, want the re-upload's time, not the commit's first upload", at)
	}
}

// The delta a row shows is measured against the last gate-passing report,
// never against a failure in between.
func TestAPIDashboardDeltaSkipsGateFailedBaselines(t *testing.T) {
	f := newFixture(t, nil)
	// 80% baseline before any gate exists.
	doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"}, testProfile)
	f.repo.Gate = store.Gate{MinCoverage: new(float64(90))}
	if err := f.store.UpdateRepo(t.Context(), f.repo); err != nil {
		t.Fatal(err)
	}
	// 50%: fails the gate, must never become a delta baseline.
	worse := "mode: set\nexample.com/m/a.go:1.1,5.2 1 1\nexample.com/m/a.go:6.1,7.2 1 0\n"
	doUpload(t, f, "secret-token", map[string]string{"commit": "c2", "branch": "main"}, worse)
	// 100%: passes. Delta must be vs c1 (80%) = +20, not vs c2 (50%) = +50.
	best := "mode: set\nexample.com/m/a.go:1.1,5.2 10 3\n"
	doUpload(t, f, "secret-token", map[string]string{"commit": "c3", "branch": "main"}, best)

	got := decodeJSON[dashboardDTO](t, get(f, "/api/ui/dashboard"))
	if len(got.Repos) != 1 {
		t.Fatalf("repos = %+v, want one row", got.Repos)
	}
	if d := got.Repos[0].Delta; d == nil || *d != 20 {
		t.Errorf("delta = %v, want +20 against the last gate-passing baseline", d)
	}
}

// sparkSeries is the sparkline the app plots: the default branch's
// reports, oldest first, capped at the last dozen.
func TestSparkSeries(t *testing.T) {
	report := func(id int64, pct float64, prID string) *store.CommitReport {
		return &store.CommitReport{UploadID: id, CommitSHA: "sha", TotalPct: pct, PRID: prID}
	}
	// Reports arrive newest first; the series reads chronologically.
	got := sparkSeries([]*store.CommitReport{report(2, 90, ""), report(1, 80, "")})
	if !slices.Equal(got, []float64{80, 90}) {
		t.Errorf("series = %v, want the two points oldest first", got)
	}
	// Only the last dozen points survive: the first of thirteen drops off.
	var many []*store.CommitReport
	for i := range 13 {
		many = append(many, report(int64(13-i), float64(62-i), ""))
	}
	if got := sparkSeries(many); len(got) != 12 || got[0] != 51 {
		t.Errorf("series = %v, want the newest twelve points", got)
	}
}

func TestAPIDashboard(t *testing.T) {
	f := newFixture(t, nil)
	min90 := 90.0
	f.repo.Gate = store.Gate{MinCoverage: &min90}
	if err := f.store.UpdateRepo(t.Context(), f.repo); err != nil {
		t.Fatal(err)
	}
	// Two reports so the row carries a series; the second fails the gate.
	doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"},
		"mode: set\nexample.com/m/a.go:1.1,5.2 10 3\n") // 100%, passes
	doUpload(t, f, "secret-token", map[string]string{"commit": "c2", "branch": "main"}, testProfile) // 80%, fails

	got := decodeJSON[dashboardDTO](t, get(f, "/api/ui/dashboard"))
	if got.NeedsOnboarding {
		t.Error("open instance asked for onboarding")
	}
	if got.Current == nil || got.Current.Prefix != "acme" || got.Current.Forge != "bitbucket" {
		t.Fatalf("current workspace = %+v, want acme on bitbucket", got.Current)
	}
	if len(got.Repos) != 1 {
		t.Fatalf("repos = %+v, want one row", got.Repos)
	}
	row := got.Repos[0]
	if row.Slug != "acme/widgets" || row.Name != "widgets" {
		t.Errorf("row names = %q/%q", row.Slug, row.Name)
	}
	if row.Coverage == nil || *row.Coverage != 80 {
		t.Errorf("coverage = %v, want 80", row.Coverage)
	}
	if row.Delta == nil || *row.Delta != -20 {
		t.Errorf("delta = %v, want -20 against the passing baseline", row.Delta)
	}
	if row.Gate != "fail" {
		t.Errorf("gate = %q, want fail", row.Gate)
	}
	if !slices.Equal(row.Series, []float64{100, 80}) {
		t.Errorf("series = %v, want the branch's two points oldest first", row.Series)
	}
	if row.UploadedAt == nil {
		t.Error("row carries no upload time")
	}
	if row.Gate != "fail" {
		t.Errorf("gate = %q, want fail (the one gated repo, not passing)", row.Gate)
	}
	if got.Stats.Reporting != "not_connected" {
		t.Errorf("reporting = %q, want not_connected", got.Stats.Reporting)
	}
	if len(got.Attention) != 1 || got.Attention[0].Kind != "failing" {
		t.Fatalf("attention = %+v, want one failing notice", got.Attention)
	}
	item := got.Attention[0]
	if item.Slug != "acme/widgets" || item.Coverage == nil || *item.Coverage != 80 ||
		item.MinCoverage == nil || *item.MinCoverage != 90 || item.StaleDays != nil {
		t.Errorf("attention item = %+v, want the raw numbers behind the sentence", item)
	}
}

// An empty instance still answers with a whole, empty dashboard — the app
// renders the empty state from it rather than from a missing field.
func TestAPIDashboardEmpty(t *testing.T) {
	// The repo exists but belongs to no registered workspace, so the
	// signed-in user is a member of nothing and sees nothing.
	f := newAuthFixture(t, &fakeProvider{identity: memberIdentity()}, nil)
	sess := signIn(t, f, "/")
	rec := get(f, "/api/ui/dashboard", sess)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	// Lists are lists even when empty: the app maps over them unguarded.
	for _, want := range []string{`"repos":[]`, `"switcher":[]`, `"attention":[]`, `"current":null`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("empty dashboard missing %s:\n%s", want, rec.Body)
		}
	}
	got := decodeJSON[dashboardDTO](t, rec)
	if got.Current != nil || len(got.Repos) != 0 || len(got.Switcher) != 0 || len(got.Attention) != 0 {
		t.Errorf("empty dashboard = %+v", got)
	}
	if !got.CanOnboard {
		t.Error("a signed-in user may register a workspace")
	}
}

// A fork PR opened from the fork's "main" uploads with branch "main". It is
// not the repo's main: the dashboard row, the repo page and the badge all
// keep reading the repo's own last main build.
func TestForkPRNamedLikeTheDefaultBranchIsNotItsHistory(t *testing.T) {
	f := newFixture(t, nil)
	doUpload(t, f, "secret-token", map[string]string{"commit": "c1", "branch": "main"}, testProfile) // 80%
	doUpload(t, f, "secret-token", map[string]string{"commit": "p1", "branch": "main", "pr_id": "7"},
		"mode: set\nexample.com/m/a.go:1.1,5.2 10 0\n") // 0%, from a fork's main

	dash := decodeJSON[dashboardDTO](t, get(f, "/api/ui/dashboard"))
	if len(dash.Repos) != 1 || dash.Repos[0].Coverage == nil || *dash.Repos[0].Coverage != 80 {
		t.Errorf("dashboard row = %+v, want main's own 80%%", dash.Repos)
	}
	if len(dash.Repos) == 1 && !slices.Equal(dash.Repos[0].Series, []float64{80}) {
		t.Errorf("sparkline = %v, want main's own 80%% only", dash.Repos[0].Series)
	}
	if dash.Current == nil || dash.Current.Coverage == nil || *dash.Current.Coverage != 80 {
		t.Errorf("workspace rollup = %+v, want 80%%", dash.Current)
	}
	repo := decodeJSON[repoPageDTO](t, get(f, "/api/ui/repos/bitbucket/acme/widgets"))
	if repo.Summary == nil || repo.Summary.Commit.SHA != "c1" {
		t.Errorf("repo page summary = %+v, want commit c1", repo.Summary)
	}
	if len(repo.Trend) != 1 || repo.Trend[0].SHA != "c1" {
		t.Errorf("repo page trend = %+v, want c1 alone", repo.Trend)
	}
	if body := get(f, "/badge/bitbucket/acme/widgets.svg").Body.String(); !strings.Contains(body, "80.0%") {
		t.Errorf("badge = %s, want 80.0%%", body)
	}
}

// Tracked is the workspace settings button, and those pages are a signed-in
// member's: an open instance's registered workspace has none to offer.
func TestAPIDashboardTrackedTakesSignIn(t *testing.T) {
	open := newFixture(t, map[string]string{})
	if got := decodeJSON[dashboardDTO](t, get(open, "/api/ui/dashboard")); got.Current == nil || got.Current.Tracked {
		t.Errorf("open instance current = %+v, want acme untracked: its settings page is a 404", got.Current)
	}
	if rec := get(open, "/api/ui/workspace-settings/bitbucket/acme"); rec.Code != http.StatusNotFound {
		t.Errorf("open instance workspace settings = %d, want 404", rec.Code)
	}

	f := newPublicFixture(t, store.VisibilityPrivate, true)
	sess := signIn(t, f, "/")
	if got := decodeJSON[dashboardDTO](t, get(f, "/api/ui/dashboard", sess)); got.Current == nil || !got.Current.Tracked {
		t.Errorf("member's current = %+v, want acme tracked", got.Current)
	}
}
