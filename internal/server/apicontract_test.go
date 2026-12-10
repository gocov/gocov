package server

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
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
// it holds one real response of every /api/ui endpoint, each marked
// `satisfies` the type the app's client declares for it, so `tsc` (part of
// `npm run build`) refuses a field the server sends and the type lacks, one
// the type requires and the server does not send, and one of the wrong
// kind. This test keeps the file equal to what the server answers today.
//
// So a DTO change fails here until the file is regenerated, and the
// regenerated file fails the web build until types.ts follows; a change to
// types.ts alone fails the web build against the file as it stands.
const apiContractFile = "../../web/src/test/api-contract.ts"

var updateAPIContract = flag.Bool("update-api-contract", false,
	"rewrite "+apiContractFile+" from the server's responses")

// contractSample is one response in the file: the constant it becomes, the
// TypeScript type it has to satisfy, and the request that produced it.
type contractSample struct {
	name, tsType string
	request      string // as the file's comment shows it
	route        string // the mux pattern that answered, e.g. "GET /api/ui/session"
	body         []byte
}

func TestUIAPIMatchesTheWebTypes(t *testing.T) {
	samples := contractSamples(t)
	// Every route the app reads has to be in the file, or a new one would
	// go unchecked. The routes are read from apiRoutes' source: the mux
	// does not list what it serves.
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	sampled := map[string]bool{}
	for _, s := range samples {
		sampled[s.route] = true
	}
	routes := regexp.MustCompile(`handle\("(GET /api/ui/[^"]+)"`).FindAllSubmatch(src, -1)
	if len(routes) == 0 {
		t.Fatal("found no GET /api/ui routes in api.go; the pattern above no longer matches how they are registered")
	}
	for _, m := range routes {
		if route := string(m[1]); !sampled[route] {
			t.Errorf("%s has no sample in contractSamples: add one, so its response is checked against the web type", route)
		}
	}

	got := renderContract(samples)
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

// contractSamples seeds two instances and asks them for every response the
// app reads: a private one whose workspace is connected to its forge and
// whose repo has a gate, two parts, a carried-forward part, a pull request
// with diff coverage and test results; and a hosted one, new enough to be
// on its onboarding page.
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
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	ff := forgefake.New()
	ff.DiffText = testPRDiff
	ff.Files = map[string]string{"m/a.go": aGoSource}
	f := &fixture{
		srv: New(Config{
			Store: st, Blobs: blobmem.New(), BaseURL: "https://gocov.example",
			Auths:            []auth.Provider{&fakeProvider{identity: memberIdentity()}},
			BitbucketConnect: &fakeBBConnect{grantForge: ff},
		}),
		store: st, forge: ff, repo: repo,
	}

	send := func(fields map[string]string, profile string) int64 {
		t.Helper()
		fields["path_prefix"] = "example.com"
		rec := doUpload(t, f, repo.Token, fields, profile)
		wantStatus(t, rec, "upload", http.StatusCreated)
		return decodeJSON[uploadResponse](t, rec).ID
	}
	send(map[string]string{"commit": "c1", "branch": "main", "part": "unit"}, testProfile)
	send(map[string]string{"commit": "c1", "branch": "main", "part": "web"}, contractWebProfile)
	// c2 uploads only its unit part; the repo carries web forward.
	second := send(map[string]string{"commit": "c2", "branch": "main", "part": "unit"}, contractBetterProfile)
	pr := send(map[string]string{"commit": "c3", "branch": "feat", "pr_id": "7", "part": "unit"}, testProfile)
	wantStatus(t, postTestResults(t, f, repo.Token, map[string]string{"commit": "c2", "branch": "main"}, report(junitReport)),
		"test results", http.StatusCreated)
	drainCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := f.srv.Drain(drainCtx); err != nil {
		t.Fatal(err)
	}

	sess := signIn(t, f, "/")
	consent := "/api/ui/mcp-authorize?" + authorizeQuery(registerMCPClient(t, f, testRedirect)).Encode()

	hosted := newHostedFixture(t, &fakeProvider{identity: memberIdentity()})
	hostedSess := hostedSignIn(t, hosted, "/", "/onboarding")

	var samples []contractSample
	add := func(name, tsType, request string, from *fixture, method, path string, rec *httptest.ResponseRecorder) {
		t.Helper()
		wantStatus(t, rec, request, http.StatusOK)
		_, route := from.srv.mux.Handler(httptest.NewRequest(method, path, nil))
		samples = append(samples, contractSample{name: name, tsType: tsType, request: request, route: route, body: rec.Body.Bytes()})
	}
	read := func(name, tsType, path string, from *fixture, cookies ...*http.Cookie) {
		t.Helper()
		// A long query (the OAuth one) is noise in the file's comment.
		shown := path
		if base, query, _ := strings.Cut(path, "?"); len(query) > 40 {
			shown = base + "?…"
		}
		add(name, tsType, "GET "+shown, from, http.MethodGet, path, get(from, path, cookies...))
	}

	read("session", "Session", "/api/ui/session", f, sess)
	read("login", "LoginInfo", "/api/ui/login", f)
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
	read("mcpConsent", "McpConsent", consent, f, sess)
	read("onboarding", "OnboardingInfo", "/api/ui/onboarding", hosted, hostedSess)

	const reveal = "/api/ui/repo-settings/reveal-token/bitbucket/acme/widgets"
	add("tokenReveal", "TokenReveal", "POST "+reveal, f, http.MethodPost, reveal, postJSON(t, f, reveal, nil, sess))
	return samples
}

// contractTime stands in for every timestamp: the store stamps rows with
// the clock, and the file has to come out the same on every run.
const contractTime = "2026-01-02T15:04:05Z"

// renderContract writes the samples as one TypeScript module.
func renderContract(samples []contractSample) []byte {
	types := map[string]bool{}
	for _, s := range samples {
		types[s.tsType] = true
	}
	var b bytes.Buffer
	b.WriteString(`// Code generated by internal/server/apicontract_test.go. DO NOT EDIT.
//
// One real response of every /api/ui endpoint the app reads, from a server
// that test seeds, each checked by tsc against the type lib/api declares for
// it. It is never imported: it exists to fail the build when the server's
// JSON and types.ts disagree. When the Go test says it is stale:
//
//   go test ./internal/server -run TestUIAPIMatchesTheWebTypes -update-api-contract
//
// then fix types.ts until the build passes. A value that is null or empty
// here says nothing about the shape it has when filled; those are listed
// above each sample.

`)
	fmt.Fprintf(&b, "import type {\n  %s,\n} from \"../lib/api/types\";\n", strings.Join(slices.Sorted(maps.Keys(types)), ",\n  "))
	for _, s := range samples {
		var v any
		dec := json.NewDecoder(bytes.NewReader(s.body))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			panic(fmt.Sprintf("%s: %v", s.request, err))
		}
		v = fixTimes(v)
		filled := map[string]bool{}
		markFilled(v, "", filled)
		var blind []string
		for _, path := range slices.Sorted(maps.Keys(filled)) {
			if !filled[path] {
				blind = append(blind, path)
			}
		}
		out, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			panic(err)
		}
		fmt.Fprintf(&b, "\n// %s\n", s.request)
		if len(blind) > 0 {
			fmt.Fprintf(&b, "// Null or empty here: %s.\n", strings.Join(blind, ", "))
		}
		fmt.Fprintf(&b, "export const %s = %s satisfies %s;\n", s.name, out, s.tsType)
	}
	return b.Bytes()
}

// fixTimes replaces every RFC 3339 timestamp in a decoded response.
func fixTimes(v any) any {
	switch v := v.(type) {
	case string:
		if _, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return contractTime
		}
	case []any:
		for i := range v {
			v[i] = fixTimes(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = fixTimes(v[k])
		}
	}
	return v
}

// markFilled records, for every path in a decoded response, whether any
// value at it is something other than null or an empty list or object:
// those are the values tsc can say nothing about. Elements of a list share
// one path, so one filled element is enough.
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
			markFilled(e, strings.TrimPrefix(path+"."+k, "."), filled)
		}
	}
	if path != "" {
		filled[path] = filled[path] || some
	}
}
