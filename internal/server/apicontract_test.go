package server

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/auth"
	blobmem "github.com/gocov/gocov/internal/blobstore/memory"
	forgefake "github.com/gocov/gocov/internal/forge/fake"
	"github.com/gocov/gocov/internal/store"
	storemem "github.com/gocov/gocov/internal/store/memory"
)

// The web app's types (web/src/lib/api/types.ts) and the DTOs in api*.go are
// two hand-written descriptions of the same JSON. apiContractFile ties them:
// it holds real /api/ui requests and responses, each marked `satisfies` the
// type the app's client declares for it, so `tsc` (part of `npm run build`)
// refuses a field one side has and the other lacks, and one of the wrong
// kind. This test keeps the file equal to what the server answers today.
//
// So a DTO change fails here until the file is regenerated, and the
// regenerated file fails the web build until types.ts follows; a change to
// types.ts alone fails the web build against the file as it stands.
//
// What it compares is what the samples hold. Two rules below keep that
// from thinning out unnoticed: every /api/ui route is sampled or listed in
// unsampledRoutes, and every field of every sampled type is filled in at
// least one sample or listed in unfilledFields. What neither rule sees: an
// optional field no sample carries, and the members of a literal union
// that no sample happens to use.
const apiContractFile = "../../web/src/test/api-contract.ts"

var updateAPIContract = flag.Bool("update-api-contract", false,
	"rewrite "+apiContractFile+" from the server's responses")

// unsampledRoutes are the routes the file leaves out, and why.
var unsampledRoutes = map[string]string{
	"POST /api/ui/github/connect":                                      "needs a GitHub App installation; TestGitHubConnect covers its answer",
	"POST /api/ui/mcp-authorize/approve":                               "answers with a one-time code, different on every run",
	"POST /api/ui/workspace-settings/rotate-token/{forge}/{prefix...}": "answers with a new random token, in the shape reveal-token is sampled in",
	"POST /api/ui/repo-settings/rotate-token/{forge}/{slug...}":        "answers with a new random token, in the shape reveal-token is sampled in",
	"POST /api/ui/workspace-settings/delete/{forge}/{prefix...}":       "answers with no body",
	"POST /api/ui/repo-settings/delete/{forge}/{slug...}":              "answers with no body",
	"POST /api/ui/workspace-settings/reveal-token/{forge}/{prefix...}": "the same handler shape as the repo's reveal-token, which is sampled",
}

// unfilledFields are the fields that are null or empty in every sample, so
// tsc learns nothing of their shape when filled, and why the seed leaves
// them so. A field that is filled in any sample of its type is checked.
var unfilledFields = map[string]string{
	"Dashboard.stats.coverage_delta":   "compares with standings a week old; every row here is stamped now",
	"Dashboard.trend[].joined":         "names a repo that arrived on a later day; every row here is stamped now",
	"Dashboard.attention[].stale_days": "set for a repo whose last upload is days old; every row here is stamped now",
}

// contractSample is one value in the file: the constant it becomes, the
// TypeScript type it has to satisfy, and where it came from.
type contractSample struct {
	name, tsType string
	origin       string // as the file's comment shows it
	route        string // the mux pattern that answered; "" for a request body
	json         []byte
}

func TestUIAPIMatchesTheWebTypes(t *testing.T) {
	samples := contractSamples(t)

	// The routes are read from apiRoutes' source: the mux does not list
	// what it serves.
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`handle\("((?:GET|POST) /api/ui/[^"]+)"`).FindAllSubmatch(src, -1)
	if len(routes) == 0 {
		t.Fatal("found no /api/ui routes in api.go; the pattern above no longer matches how they are registered")
	}
	sampled := map[string]bool{}
	for _, s := range samples {
		sampled[s.route] = true
	}
	registered := map[string]bool{}
	for _, m := range routes {
		route := string(m[1])
		registered[route] = true
		_, exempt := unsampledRoutes[route]
		switch {
		case !sampled[route] && !exempt:
			t.Errorf("%s has no sample in contractSamples: add one, so its answer is checked against the web type, or say in unsampledRoutes why not", route)
		case sampled[route] && exempt:
			t.Errorf("%s is sampled now; take it out of unsampledRoutes", route)
		}
	}
	for route := range unsampledRoutes {
		if !registered[route] {
			t.Errorf("unsampledRoutes lists %s, which api.go does not register", route)
		}
	}

	filled := map[string]bool{}
	for _, s := range samples {
		markFilled(decodeSample(t, s), s.tsType, filled)
	}
	for _, field := range slices.Sorted(maps.Keys(filled)) {
		_, known := unfilledFields[field]
		switch {
		case !filled[field] && !known:
			t.Errorf("%s is null or empty in every sample, so its shape goes unchecked: seed it in contractSamples, or say in unfilledFields why not", field)
		case filled[field] && known:
			t.Errorf("%s is filled now; take it out of unfilledFields", field)
		}
		if _, placed := placeholders[field]; strings.HasSuffix(field, "_ms") && !placed && !reportedMillis[field] {
			t.Errorf("%s counts milliseconds: give it a value in placeholders if the server times it, or list it in reportedMillis if it comes from the upload", field)
		}
	}
	for list, fields := range map[string]iter.Seq[string]{
		"unfilledFields": maps.Keys(unfilledFields),
		"placeholders":   maps.Keys(placeholders),
		"reportedMillis": maps.Keys(reportedMillis),
	} {
		for field := range fields {
			if _, seen := filled[field]; !seen {
				t.Errorf("%s lists %s, which no sample has", list, field)
			}
		}
	}

	got := renderContract(t, samples)
	if *updateAPIContract {
		if err := os.WriteFile(apiContractFile, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(apiContractFile)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got, want) {
		return
	}
	// The first line that differs, for a CI log where nobody can diff.
	gotLines, wantLines := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	line := 0
	for line < len(gotLines) && line < len(wantLines) && gotLines[line] == wantLines[line] {
		line++
	}
	at := func(lines []string) string {
		if line < len(lines) {
			return lines[line]
		}
		return "(end of file)"
	}
	t.Fatalf(`%s no longer matches what /api/ui answers; first difference at line %d:
  file:   %s
  server: %s
Regenerate it and let the web build say what types.ts is missing:
  go test ./internal/server -run TestUIAPIMatchesTheWebTypes -update-api-contract
  npm --prefix web run build`, apiContractFile, line+1, at(wantLines), at(gotLines))
}

const (
	// A second part of the same commits, so a report is merged from two.
	contractWebProfile = `mode: set
example.com/m/web.go:1.1,4.2 3 1
example.com/m/web.go:6.1,8.2 2 0
`
	// The first profile with its uncovered block covered: a later commit
	// that moved the total.
	contractBetterProfile = `mode: set
example.com/m/a.go:1.1,5.2 6 1
example.com/m/a.go:7.1,9.2 2 1
example.com/m/b.go:1.1,3.2 2 1
`
)

// contractSamples seeds two instances and asks them for what the app reads
// and sends. The private one has analytics on, a workspace connected to its
// forge, a repo with a gate, two parts, a carried-forward part, a pull
// request with diff coverage and test results, and a second repo failing
// its gate. The hosted one is new enough to be on its onboarding page.
func contractSamples(t *testing.T) []contractSample {
	t.Helper()
	ctx := t.Context()

	st := storemem.New()
	ws := &store.Workspace{
		Forge: "bitbucket", Prefix: "acme", Token: "ws-secret", DefaultBranch: "main",
		Gate: store.Gate{MinCoverage: new(float64(50)), MinDiffCoverage: new(float64(40)), MaxCoverageDrop: new(float64(10))},
	}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := st.SetWorkspaceGrant(ctx, ws.ID, "bitbucket", store.Grant{Account: "covbot", RefreshToken: "rt-0"}); err != nil {
		t.Fatal(err)
	}
	repo := &store.Repo{
		Forge: "bitbucket", Slug: "acme/widgets", Token: "secret-token", DefaultBranch: "main",
		Gate:              store.Gate{MinCoverage: new(float64(60)), MinDiffCoverage: new(float64(50)), MaxCoverageDrop: new(float64(5))},
		IgnorePaths:       []string{"**/generated/**"},
		CarryforwardParts: []string{"web"},
	}
	failing := &store.Repo{
		Forge: "bitbucket", Slug: "acme/legacy", Token: "legacy-token", DefaultBranch: "main",
		Gate: store.Gate{MinCoverage: new(float64(95))},
	}
	for _, r := range []*store.Repo{repo, failing} {
		if err := st.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ff := forgefake.New()
	ff.DiffText = testPRDiff
	ff.Files = map[string]string{"m/a.go": aGoSource}
	f := &fixture{
		srv: New(Config{
			Store: st, Blobs: blobmem.New(), BaseURL: "https://gocov.example",
			Auths:            []auth.Provider{&fakeProvider{identity: memberIdentity()}},
			BitbucketConnect: &fakeBBConnect{grantForge: ff},
			PostHog:          PostHog{Key: "phc_contract", Host: "https://eu.i.posthog.com"},
		}),
		store: st, forge: ff, repo: repo,
	}

	send := func(token string, fields map[string]string, profile string) int64 {
		t.Helper()
		fields["path_prefix"] = "example.com"
		rec := doUpload(t, f, token, fields, profile)
		wantStatus(t, rec, "upload", http.StatusCreated)
		return decodeJSON[uploadResponse](t, rec).ID
	}
	// unit after web, so c2's unit part finds c1's as its baseline and the
	// source view has a file to compare with.
	send(repo.Token, map[string]string{"commit": "c1", "branch": "main", "part": "web"}, contractWebProfile)
	send(repo.Token, map[string]string{"commit": "c1", "branch": "main", "part": "unit"}, testProfile)
	// c2 uploads only its unit part; the repo carries web forward.
	second := send(repo.Token, map[string]string{"commit": "c2", "branch": "main", "part": "unit"}, contractBetterProfile)
	pr := send(repo.Token, map[string]string{"commit": "c3", "branch": "feat", "pr_id": "7", "part": "unit"}, testProfile)
	send(failing.Token, map[string]string{"commit": "l1", "branch": "main"}, testProfile)
	wantStatus(t, postTestResults(t, f, repo.Token, map[string]string{"commit": "c2", "branch": "main"}, report(junitReport)),
		"test results", http.StatusCreated)
	drainCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := f.srv.Drain(drainCtx); err != nil {
		t.Fatal(err)
	}

	sess := signIn(t, f, "/")
	consent := authorizeQuery(registerMCPClient(t, f, testRedirect))
	refused := authorizeQuery(consent.Get("client_id"))
	refused.Set("resource", "https://elsewhere.example/mcp")

	hosted := newHostedFixture(t, &fakeProvider{identity: memberIdentity()})
	hostedSess := hostedSignIn(t, hosted, "/", "/onboarding")

	var samples []contractSample
	answer := func(name, tsType string, from *fixture, method, path string, rec *httptest.ResponseRecorder) {
		t.Helper()
		// A long query (the OAuth one) is noise in the file's comment.
		shown := path
		if base, query, _ := strings.Cut(path, "?"); len(query) > 40 {
			shown = base + "?…"
		}
		wantStatus(t, rec, method+" "+shown, http.StatusOK)
		_, route := from.srv.mux.Handler(httptest.NewRequest(method, path, nil))
		samples = append(samples, contractSample{name: name, tsType: tsType, origin: method + " " + shown, route: route, json: rec.Body.Bytes()})
	}
	read := func(name, tsType, path string, from *fixture, cookies ...*http.Cookie) {
		t.Helper()
		answer(name, tsType, from, http.MethodGet, path, get(from, path, cookies...))
	}
	// write posts body and samples the answer; a body with a type of its
	// own is sampled too, so the app's input types are held to what the
	// server accepts (it refuses a field it does not know).
	write := func(name, tsType, path string, from *fixture, cookie *http.Cookie, bodyType string, body any) {
		t.Helper()
		if bodyType != "" {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			samples = append(samples, contractSample{name: name + "Input", tsType: bodyType, origin: "the body of POST " + path, json: raw})
		}
		answer(name, tsType, from, http.MethodPost, path, postJSON(t, from, path, body, cookie))
	}

	read("session", "Session", "/api/ui/session", f, sess)
	read("login", "LoginInfo", "/api/ui/login", f)
	read("loginDenied", "LoginInfo", "/api/ui/login?denied=1", f)
	read("dashboard", "Dashboard", "/api/ui/dashboard", f, sess)
	read("repoPage", "RepoPage", "/api/ui/repos/bitbucket/acme/widgets", f, sess)
	read("repoUploads", "RepoUploads", "/api/ui/repo-uploads/bitbucket/acme/widgets", f, sess)
	read("pullRequestUpload", "UploadPage", fmt.Sprintf("/api/ui/uploads/%d", pr), f, sess)
	read("mergedUpload", "UploadPage", fmt.Sprintf("/api/ui/uploads/%d?parts=merged", second), f, sess)
	read("sourcePage", "SourcePage", fmt.Sprintf("/api/ui/uploads/%d/files/example.com/m/a.go", second), f, sess)
	read("workspaceSettings", "WorkspaceSettings", "/api/ui/workspace-settings/bitbucket/acme", f, sess)
	read("repoSettings", "RepoSettings", "/api/ui/repo-settings/bitbucket/acme/widgets", f, sess)
	read("setupInfo", "SetupInfo", "/api/ui/workspace-setup/bitbucket/acme", f, sess)
	read("setupStatus", "SetupStatus", "/api/ui/workspace-setup-status/bitbucket/acme", f, sess)
	read("mcpConsent", "McpConsent", "/api/ui/mcp-authorize?"+consent.Encode(), f, sess)
	read("mcpRefusedConsent", "McpConsent", "/api/ui/mcp-authorize?"+refused.Encode(), f, sess)
	read("onboarding", "OnboardingInfo", "/api/ui/onboarding", hosted, hostedSess)

	// The writes come last: they change what the reads above would say.
	gate := map[string]any{"min_coverage": 70, "min_diff_coverage": 55, "max_coverage_drop": 3}
	write("tokenReveal", "TokenReveal", "/api/ui/repo-settings/reveal-token/bitbucket/acme/widgets", f, sess, "", nil)
	write("savedRepoSettings", "RepoSettings", "/api/ui/repo-settings/save/bitbucket/acme/widgets", f, sess, "RepoSettingsInput", map[string]any{
		"default_branch": "main", "gate": gate, "ignore_paths": "**/generated/**",
		"carryforward_parts": "web", "public_reports": true,
	})
	write("savedWorkspaceSettings", "WorkspaceSettings", "/api/ui/workspace-settings/save/bitbucket/acme", f, sess, "WorkspaceSettingsInput", map[string]any{
		"default_branch": "main", "report_retention_days": 90, "gate": gate,
	})
	write("disconnectedWorkspace", "WorkspaceSettings", "/api/ui/workspace-settings/disconnect/bitbucket/acme", f, sess, "", nil)
	write("registered", "RegisterResult", "/api/ui/onboarding/register", hosted, hostedSess, "RegisterInput", map[string]any{"prefix": "acme"})
	return samples
}

// contractTime and contractDate stand in for every timestamp and every
// date: the store stamps rows with the clock and the dashboard's trend is
// dated from it, and the file has to come out the same on every run and
// every day. What they do not cover is a run that crosses midnight UTC
// between the seeding uploads and the dashboard's answer: its trend has two
// days where the file has one.
const (
	contractTime = "2026-01-02T15:04:05Z"
	contractDate = "2026-01-02"
)

// placeholders are the fields whose value something other than the seed
// decides, by the path markFilled gives them, and what the file holds for
// each: only a change to a DTO should move the file.
var placeholders = map[string]any{
	// The server times it on the machine it runs on: under a millisecond
	// on a laptop, one or two under the race detector on a CI runner.
	"UploadPage.provenance.process_ms": json.Number("0"),
	// hosted.PinnedCLIVersion, which a release moves in a pull request
	// that touches no DTO and regenerates nothing.
	"SetupInfo.cli_version": "v0.0.0",
}

// reportedMillis are the other fields that count milliseconds: the value
// came with the upload and is the same on every run. A field ending in _ms
// has to be here or in placeholders, so that nobody learns which it is from
// a failure on main.
var reportedMillis = map[string]bool{"RepoPage.tests.slowest[].duration_ms": true}

// decodeSample reads a sample's JSON with what the seed does not decide
// replaced.
func decodeSample(t *testing.T, s contractSample) any {
	t.Helper()
	var v any
	dec := json.NewDecoder(bytes.NewReader(s.json))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%s: %v", s.origin, err)
	}
	return fixSample(v, s.tsType)
}

// renderContract writes the samples as one TypeScript module.
func renderContract(t *testing.T, samples []contractSample) []byte {
	t.Helper()
	types := map[string]bool{}
	for _, s := range samples {
		types[s.tsType] = true
	}
	var b bytes.Buffer
	b.WriteString(`// Code generated by TestUIAPIMatchesTheWebTypes (internal/server/apicontract_test.go). DO NOT EDIT.
// Real /api/ui requests and answers, checked by tsc against lib/api/types.ts; never imported.
// Regenerate: go test ./internal/server -run TestUIAPIMatchesTheWebTypes -update-api-contract

`)
	fmt.Fprintf(&b, "import type {\n  %s,\n} from \"../lib/api/types\";\n", strings.Join(slices.Sorted(maps.Keys(types)), ",\n  "))
	for _, s := range samples {
		out, err := json.MarshalIndent(decodeSample(t, s), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "\n// %s\nexport const %s = %s satisfies %s;\n", s.origin, s.name, out, s.tsType)
	}
	return b.Bytes()
}

// fixSample replaces what the seed does not decide in a decoded sample:
// every RFC 3339 timestamp, every date, and the fields in placeholders.
// path is v's, as markFilled builds it. A placeholder stands in only for a
// value of its own kind: a field that turned null, or from a number into a
// string, is a change of shape, which the file has to show.
func fixSample(v any, path string) any {
	if fixed, ok := placeholders[path]; ok && reflect.TypeOf(v) == reflect.TypeOf(fixed) {
		return fixed
	}
	switch v := v.(type) {
	case string:
		if _, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return contractTime
		}
		if _, err := time.Parse(time.DateOnly, v); err == nil {
			return contractDate
		}
	case []any:
		for i := range v {
			v[i] = fixSample(v[i], path+"[]")
		}
	case map[string]any:
		for k := range v {
			v[k] = fixSample(v[k], path+"."+k)
		}
	}
	return v
}

// What the seed does not decide in an answer does not reach the file,
// whatever machine made it and whichever release it is: a timestamp, a
// date, a time the server measured, the CLI version it pins. A duration the
// upload reported is the upload's, and stays; so does a field that changed
// its kind, which is the server's doing.
func TestContractSamplesHoldOnlyWhatTheSeedDecides(t *testing.T) {
	for _, tc := range []struct{ tsType, answer, want string }{
		{"UploadPage", `{"provenance":{"process_ms":7,"received_at":"2031-05-06T07:08:09.123Z"}}`,
			`{"provenance":{"process_ms":0,"received_at":"2026-01-02T15:04:05Z"}}`},
		{"UploadPage", `{"provenance":{"process_ms":"7ms"}}`, `{"provenance":{"process_ms":"7ms"}}`},
		{"SetupInfo", `{"cli_version":"v9.8.7"}`, `{"cli_version":"v0.0.0"}`},
		{"SetupInfo", `{"cli_version":null}`, `{"cli_version":null}`},
		{"RepoPage", `{"tests":{"slowest":[{"duration_ms":7,"name":"2031"}]},"trend":[{"date":"2031-05-06"}]}`,
			`{"tests":{"slowest":[{"duration_ms":7,"name":"2031"}]},"trend":[{"date":"2026-01-02"}]}`},
	} {
		got, err := json.Marshal(decodeSample(t, contractSample{tsType: tc.tsType, origin: "a sample", json: []byte(tc.answer)}))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s %s\n   came out as %s\n          want %s", tc.tsType, tc.answer, got, tc.want)
		}
	}
}

// markFilled records, for every field under path in a decoded sample,
// whether any value seen at it is something other than null or an empty
// list or object: those are the values tsc can say nothing about. Elements
// of a list share one path, so one filled element is enough.
func markFilled(v any, path string, filled map[string]bool) {
	some := true
	switch v := v.(type) {
	case nil:
		some = false
	case []any:
		some = len(v) > 0
		for _, e := range v {
			markFilled(e, path+"[]", filled)
		}
	case map[string]any:
		some = len(v) > 0
		for k, e := range v {
			markFilled(e, path+"."+k, filled)
		}
	}
	filled[path] = filled[path] || some
}
