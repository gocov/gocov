package server

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gocov/gocov/internal/core"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/store"
)

// The dashboard (GET /) is scoped to one workspace at a time. A workspace is a
// group of repos sharing a slug prefix; a tracked store.Workspace row enriches
// the group with reporting state and a settings page, but an untracked prefix
// (open instances, or repos whose workspace was never registered) still gets a
// group so its repos remain visible. The switcher moves between groups via
// ?ws=<forge>/<prefix>.

const dashStaleAfter = 14 * 24 * time.Hour

// dashDeltaDays is how far back the workspace coverage chart reaches and
// its delta compares, in UTC days.
const dashDeltaDays = 30

// dashGroup is one switcher group while the dashboard is assembled: a
// workspace (tracked or not) and the visible repos bucketed into it.
type dashGroup struct {
	key   wsKey
	ws    *store.Workspace // nil for an untracked group
	repos []*store.Repo
}

// dashboardDTO is the dashboard as the app reads it: the selected
// workspace, the switcher over every group the viewer can pick, the
// selected group's repos, and the rollups (stats + needs-attention)
// derived from them — minus the sentences, which are the app's to write.
type dashboardDTO struct {
	// NeedsOnboarding is the state a hosted user with no workspace lands
	// in: the app routes itself to onboarding. The rest is then empty.
	NeedsOnboarding bool           `json:"needs_onboarding"`
	CanOnboard      bool           `json:"can_onboard"`
	Current         *wsGroupDTO    `json:"current"`
	Switcher        []wsGroupDTO   `json:"switcher"`
	Repos           []dashRepoDTO  `json:"repos"`
	Stats           dashStatsDTO   `json:"stats"`
	Trend           []dashPointDTO `json:"trend"`
	Attention       []attentionDTO `json:"attention"`
}

// wsGroupDTO is one workspace in the switcher.
type wsGroupDTO struct {
	Forge     string   `json:"forge"`
	Prefix    string   `json:"prefix"`
	RepoCount int      `json:"repo_count"`
	Coverage  *float64 `json:"coverage"`
	Current   bool     `json:"current"`
	// Tracked marks a registered workspace the viewer has a settings page
	// for: a signed-in member's. With sign-in off nobody does (signedIn).
	Tracked bool `json:"tracked"`
}

// dashRepoDTO is one row of the repositories table.
type dashRepoDTO struct {
	Forge      string     `json:"forge"`
	Slug       string     `json:"slug"`
	Name       string     `json:"name"`
	Coverage   *float64   `json:"coverage"`
	Delta      *float64   `json:"delta"`
	Gate       string     `json:"gate"` // pass / fail / none
	Stale      bool       `json:"stale"`
	Series     []float64  `json:"series"`
	UploadedAt *time.Time `json:"uploaded_at"`
}

// dashStatsDTO is the rollup above the tables.
// Gate and staleness counts are not among them: the app counts its rows
// for the filter tabs anyway (repoCounts), and the stat tiles read the same.
type dashStatsDTO struct {
	Coverage *float64 `json:"coverage"`
	// CoverageDelta is how the workspace's coverage moved over DeltaDays,
	// on the repos that had a report then (workspaceDelta); null when none
	// did — then being the trend's first point, the end of the day DeltaDays
	// ago. DeltaNewer counts the repos it leaves out: reported now, not then.
	CoverageDelta *float64 `json:"coverage_delta"`
	DeltaDays     int      `json:"delta_days"`
	DeltaNewer    int      `json:"delta_newer"`
	Reporting     string   `json:"reporting"` // connected / not_connected / broken
	ReportingAs   string   `json:"reporting_as"`
}

// dashPointDTO is a day of the workspace coverage chart: the figure as it
// stood at the day's end (UTC), and the repos it counts from that day on —
// the ones a jump in the line is owed to rather than to tests that changed.
type dashPointDTO struct {
	Date     string   `json:"date"` // YYYY-MM-DD
	Coverage float64  `json:"coverage"`
	Joined   []string `json:"joined"`
}

// attentionDTO is one needs-attention notice as data: which condition
// raised it and the numbers behind it. The app writes the sentence.
type attentionDTO struct {
	Kind        string   `json:"kind"` // failing / stale
	Forge       string   `json:"forge"`
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Coverage    *float64 `json:"coverage"`
	MinCoverage *float64 `json:"min_coverage"`
	StaleDays   *int     `json:"stale_days"`
}

// reportingStates maps a workspace's reporting state to the word the
// dashboard reports it with.
var reportingStates = map[string]string{"on": "connected", "off": "not_connected", "broken": "broken"}

// handleAPIDashboard implements GET /api/ui/dashboard?ws=.
func (s *Server) handleAPIDashboard(w http.ResponseWriter, r *http.Request) {
	dto := &dashboardDTO{
		// A signed-in user may register a workspace; an open instance has
		// no identity to register from.
		CanOnboard: currentUser(r) != nil,
		Switcher:   []wsGroupDTO{},
		Repos:      []dashRepoDTO{},
		Trend:      []dashPointDTO{},
		Attention:  []attentionDTO{},
	}
	tracked, err := s.viewerWorkspaces(r)
	if err != nil {
		s.internalError(w, "scoping repos", err)
		return
	}
	scope := s.scopeFor(tracked)
	// A hosted user without a single workspace membership would see a
	// permanently empty dashboard; onboarding is the only useful screen
	// for them, and the app routes itself there.
	if s.hosted && scope.scoped && len(scope.prefixes) == 0 && currentUser(r) != nil {
		dto.NeedsOnboarding = true
		s.writeJSON(w, dto)
		return
	}
	if err := s.buildDashboard(r, dto, strings.TrimSpace(r.FormValue("ws")), scope, tracked); err != nil {
		s.internalError(w, "building dashboard", err)
		return
	}
	s.writeJSON(w, dto)
}

// buildDashboard fills the dashboard for the given ?ws selection. With no
// repos and no tracked workspaces at all it leaves dto empty, which the
// app shows as the empty state. tracked is viewerWorkspaces and scope is
// derived from it, both resolved once by the handler.
func (s *Server) buildDashboard(r *http.Request, dto *dashboardDTO, selected string, scope repoScope, tracked []*store.Workspace) error {
	ctx := r.Context()
	repos, err := s.visibleRepos(ctx, scope)
	if err != nil {
		return err
	}

	// Seed groups from the viewer's tracked workspaces so a workspace with no
	// uploads yet still appears in the switcher; then bucket every visible repo,
	// creating an untracked group for any prefix that has no workspace row.
	// Groups are keyed by wsKey: the GitHub org and the GitLab group of
	// one name are two workspaces, and the switcher lists both.
	groups := map[wsKey]*dashGroup{}
	for _, ws := range tracked {
		key := wsKey{ws.Forge, ws.Prefix}
		groups[key] = &dashGroup{key: key, ws: ws}
	}
	for _, repo := range repos {
		// visibleRepos already scoped the list; checking again keeps one
		// tenant's repos out of another's dashboard should it ever not.
		if !scope.allows(repo) {
			continue
		}
		key := wsKey{repo.Forge, s.groupPrefix(repo, tracked)}
		g := groups[key]
		if g == nil {
			g = &dashGroup{key: key}
			groups[key] = g
		}
		g.repos = append(g.repos, repo)
	}
	if len(groups) == 0 {
		return nil
	}
	order := slices.SortedFunc(maps.Keys(groups), compareWsKey)

	// Resolve the selected group (?ws=forge/prefix); fall back to the
	// first when ?ws is missing or names a group the viewer cannot see.
	forge, prefix, _ := strings.Cut(selected, "/")
	cur := groups[wsKey{forge, prefix}]
	if cur == nil {
		cur = groups[order[0]]
	}

	// Every group previews its coverage from its repos' latest reports,
	// read for all of them at once.
	var ids []int64
	for _, g := range groups {
		for _, repo := range g.repos {
			ids = append(ids, repo.ID)
		}
	}
	latest, err := s.latestReports(ctx, ids)
	if err != nil {
		// The previews are decoration; the page still works without them.
		s.log.Warn("loading dashboard previews", "err", err)
	}
	for _, k := range order {
		g := groupDTO(groups[k], latest, currentUser(r) != nil)
		g.Current = groups[k] == cur
		dto.Switcher = append(dto.Switcher, g)
		if g.Current {
			dto.Current = &g
		}
	}
	s.fillCurrent(r, dto, cur)
	return nil
}

// visibleRepos lists the repos the scope admits. A scoped viewer reads only
// their workspaces' repos, not every tenant's; nested GitLab memberships
// can list a project twice, so the union is de-duplicated, then ordered
// like ListRepos.
func (s *Server) visibleRepos(ctx context.Context, scope repoScope) ([]*store.Repo, error) {
	if !scope.scoped {
		return s.store.ListRepos(ctx)
	}
	seen := map[int64]bool{}
	var out []*store.Repo
	for k := range scope.prefixes {
		repos, err := s.store.ListWorkspaceRepos(ctx, k.forge, k.prefix)
		if err != nil {
			return nil, err
		}
		for _, repo := range repos {
			if !seen[repo.ID] {
				seen[repo.ID] = true
				out = append(out, repo)
			}
		}
	}
	slices.SortFunc(out, func(a, b *store.Repo) int {
		return cmp.Or(cmp.Compare(a.Forge, b.Forge), cmp.Compare(a.Slug, b.Slug))
	})
	return out, nil
}

// latestReports returns each repo's newest report on its default branch's
// own history, keyed by repo id; repos without one are absent. Like every
// DefaultBranchReports read it leaves DiffCoverage unloaded.
func (s *Server) latestReports(ctx context.Context, repoIDs []int64) (map[int64]*store.CommitReport, error) {
	reports, err := s.store.DefaultBranchReports(ctx, repoIDs, 1)
	if err != nil {
		return nil, err
	}
	latest := make(map[int64]*store.CommitReport, len(reports))
	for id, rs := range reports {
		latest[id] = rs[0]
	}
	return latest, nil
}

// viewerWorkspaces lists the workspaces the switcher may offer: the signed-in
// user's memberships, or every tracked workspace on an open instance.
func (s *Server) viewerWorkspaces(r *http.Request) ([]*store.Workspace, error) {
	if u := currentUser(r); u != nil {
		return s.store.ListWorkspacesForUser(r.Context(), u.ID)
	}
	if !s.authEnabled() {
		return s.store.ListWorkspaces(r.Context())
	}
	return nil, nil
}

// groupPrefix resolves the switcher group a repo belongs to: its most specific
// tracked workspace prefix, or the leading slug segment when none is tracked.
func (s *Server) groupPrefix(repo *store.Repo, tracked []*store.Workspace) string {
	if ws := owningWorkspace(repo, tracked); ws != nil {
		return ws.Prefix
	}
	return ownerOf(repo.Slug)
}

// groupDTO is a group's switcher entry: its identity, a repo count, and a
// weighted-coverage rollup over its repos' latest default-branch reports
// (latest, by repo id), so the picker previews each workspace's health.
// signedIn is whether the viewer is, which a settings page takes.
func groupDTO(g *dashGroup, latest map[int64]*store.CommitReport, signedIn bool) wsGroupDTO {
	var covered, total int64
	for _, repo := range g.repos {
		if cr := latest[repo.ID]; cr != nil {
			covered += cr.CoveredStmts
			total += cr.TotalStmts
		}
	}
	return wsGroupDTO{
		Forge:     g.key.forge,
		Prefix:    g.key.prefix,
		RepoCount: len(g.repos),
		Coverage:  optPct(total > 0, profile.Percent(covered, total)),
		Tracked:   g.ws != nil && signedIn,
	}
}

// fillCurrent builds the selected group's repo rows, the stat rollup and the
// needs-attention list. Repos in the selected group get the full treatment
// (delta + sparkline), from their default branches' recent reports, read
// for the whole group at once.
func (s *Server) fillCurrent(r *http.Request, dto *dashboardDTO, cur *dashGroup) {
	ids := make([]int64, len(cur.repos))
	for i, repo := range cur.repos {
		ids[i] = repo.ID
	}
	history, err := s.store.DefaultBranchReports(r.Context(), ids, trendReportLimit)
	if err != nil {
		// Without history no row can be drawn, as when each repo's own
		// read used to fail; the stats below still describe the group.
		s.log.Warn("loading dashboard rows", "err", err)
		cur = &dashGroup{key: cur.key, ws: cur.ws}
	}
	var covered, total int64
	names := make(map[int64]string, len(cur.repos))
	for _, repo := range cur.repos {
		reports := history[repo.ID]
		row := dashRepoDTO{
			Forge:  repo.Forge,
			Slug:   repo.Slug,
			Name:   strings.TrimPrefix(repo.Slug, cur.key.prefix+"/"),
			Gate:   "none",
			Series: sparkSeries(reports),
		}
		names[repo.ID] = row.Name
		latest, base := core.ReportBaseline(reports)
		if latest != nil {
			row.Coverage = new(latest.TotalPct)
			// UpdatedAt, not CreatedAt: a re-upload of the same commit
			// moves only UpdatedAt, and it is an upload all the same.
			row.UploadedAt = new(latest.UpdatedAt)
			row.Stale = time.Since(latest.UpdatedAt) > dashStaleAfter
			covered += latest.CoveredStmts
			total += latest.TotalStmts
			row.Gate = gateState(store.JudgedGate(latest.Gate, repo.Gate), latest.GateFailed)
		}
		if base != nil {
			row.Delta = new(latest.TotalPct - base.TotalPct)
		}
		dto.Repos = append(dto.Repos, row)
		dto.Attention = append(dto.Attention, attention(repo, row, latest)...)
	}

	// Rows go out in slug order; the app sorts them (compareRepos), lowest
	// coverage first by default.

	// Attention reads most-severe first: failing, then stale, then no-gate.
	slices.SortStableFunc(dto.Attention, func(a, b attentionDTO) int {
		return cmp.Compare(attnRank(a.Kind), attnRank(b.Kind))
	})

	dto.Stats = dashStatsDTO{Coverage: optPct(total > 0, profile.Percent(covered, total)), DeltaDays: dashDeltaDays}
	if len(history) > 0 {
		days := trendDays(time.Now())
		standings, err := s.store.DefaultBranchStandings(r.Context(), ids, days)
		if err != nil {
			// The chart and the delta are decoration on the figure; the
			// figure stands without them.
			s.log.Warn("loading workspace coverage history", "err", err)
		} else {
			dto.Stats.CoverageDelta, dto.Stats.DeltaNewer = workspaceDelta(standings)
			dto.Trend = workspaceTrend(standings, names, days)
		}
	}
	dto.Stats.Reporting, dto.Stats.ReportingAs = dashReporting(cur.ws)
}

// trendDays are the moments the workspace chart plots: the ends of the UTC
// day dashDeltaDays before now's, of each day after it, and of today, which
// is still to come — so today's standing is every repo's newest report.
func trendDays(now time.Time) []time.Time {
	y, m, d := now.UTC().Date()
	days := make([]time.Time, dashDeltaDays+1)
	for i := range days {
		days[i] = time.Date(y, m, d-dashDeltaDays+i+1, 0, 0, 0, 0, time.UTC)
	}
	return days
}

// workspaceDelta is how the workspace's coverage figure moved over the
// standings (DefaultBranchStandings at trendDays), like for like: on the
// repos that had a report at the first, their standing then against their
// newest now, at the last, weighted by statements. A repo whose first
// report came later is left out and counted (newer), so the delta measures
// tests that changed, not repos that joined — a large, thinly tested repo
// arriving would otherwise read as a drop nobody caused; so does a repo
// whose default branch moved since, as it has no report then on the branch
// it reads now. nil when no repo had a report then.
//
// It is the figure's own movement, not a build's comparison, so none of
// core's baseline rules (baseline.go) apply: a gate-failing report counts
// on either side, as it counts in the figure.
func workspaceDelta(standings map[int64][]*store.CommitReport) (delta *float64, newer int) {
	var thenCovered, thenTotal, nowCovered, nowTotal int64
	for _, at := range standings {
		old, cur := at[0], at[len(at)-1]
		if old == nil {
			newer++
			continue
		}
		thenCovered, thenTotal = thenCovered+old.CoveredStmts, thenTotal+old.TotalStmts
		nowCovered, nowTotal = nowCovered+cur.CoveredStmts, nowTotal+cur.TotalStmts
	}
	return optPct(thenTotal > 0 && nowTotal > 0,
		profile.Percent(nowCovered, nowTotal)-profile.Percent(thenCovered, thenTotal)), newer
}

// workspaceTrend is the workspace's coverage figure at the end of each of
// days: every repo's standing then, weighted by statements, as the figure
// is now — so the last point is the figure. Unlike the delta it counts every
// repo, so a repo arriving moves the line; the point names it (by names,
// the rows'), unless it is the first point, where the chart starts. Days
// before any repo had statements have no point.
func workspaceTrend(standings map[int64][]*store.CommitReport, names map[int64]string, days []time.Time) []dashPointDTO {
	points := []dashPointDTO{}
	for i, end := range days {
		var covered, total int64
		joined := []string{}
		for id, at := range standings {
			cr := at[i]
			if cr == nil {
				continue
			}
			covered, total = covered+cr.CoveredStmts, total+cr.TotalStmts
			if len(points) > 0 && at[i-1] == nil {
				joined = append(joined, names[id])
			}
		}
		if total == 0 {
			continue
		}
		slices.Sort(joined)
		points = append(points, dashPointDTO{
			Date:     end.AddDate(0, 0, -1).Format(time.DateOnly),
			Coverage: profile.Percent(covered, total),
			Joined:   joined,
		})
	}
	return points
}

// attention returns the needs-attention entries a repo warrants: a failing
// gate or a stale feed — things that happened. A repo without a gate is a
// standing choice, not an event: listing it made the section permanent,
// and a notice that is always there stops being read. The table still
// offers "Set a gate" on its row and counts it under the No gate filter.
func attention(repo *store.Repo, row dashRepoDTO, latest *store.CommitReport) []attentionDTO {
	var out []attentionDTO
	item := func(kind string) attentionDTO {
		return attentionDTO{Kind: kind, Forge: repo.Forge, Slug: repo.Slug, Name: row.Name, Coverage: new(latest.TotalPct)}
	}
	if row.Gate == "fail" {
		a := item("failing")
		// Quote the minimum only when that is the rule that failed, at the
		// threshold it was judged by; a diff-coverage or drop failure
		// leaves it out, and the app says only that the gate failed.
		if g := store.JudgedGate(latest.Gate, repo.Gate); core.MinCoverageFailed(g, latest.TotalPct) {
			a.MinCoverage = g.MinCoverage
		}
		out = append(out, a)
	}
	if row.Stale {
		a := item("stale")
		a.StaleDays = new(int(time.Since(*row.UploadedAt).Hours() / 24))
		out = append(out, a)
	}
	return out
}

// dashReporting is the Reporting stat for the current group's tracked
// workspace connection. Untracked groups (or deployments without a
// one-click mechanism) read as not connected, and only a working
// connection names who it posts as.
func dashReporting(ws *store.Workspace) (state, as string) {
	if ws == nil {
		return reportingStates["off"], ""
	}
	state, account := reportingState(ws)
	if state == "on" {
		// The GitHub App has no granting account; it posts as its bot.
		as = cmp.Or(account, appAccount)
	}
	return reportingStates[state], as
}

func attnRank(cause string) int {
	if cause == "failing" {
		return 0
	}
	return 1
}

// sparkSeries is a repo's recent default-branch coverage, oldest first:
// the points the dashboard plots as a sparkline and hands the app to draw
// its own. The reports are DefaultBranchReports', so no PR build is among
// them; only the last dozen points are kept, since older ones crowd the
// glyph. Never nil: a repo without reports plots an empty series.
func sparkSeries(reports []*store.CommitReport) []float64 {
	series := []float64{}
	for _, report := range slices.Backward(reports) {
		series = append(series, report.TotalPct)
	}
	if len(series) > 12 {
		series = series[len(series)-12:]
	}
	return series
}
