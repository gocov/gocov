package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/gocov/gocov/internal/config"
	"github.com/gocov/gocov/internal/forge"
	"github.com/gocov/gocov/internal/readapi"
)

// gocov report reads a commit's merged report back from the server's read
// API (GET /api/v1/reports/…) and prints what an agent or a person fixing
// the change needs: the totals, and the changed lines no test ran. A
// public repo needs no credential; a private one is read with whatever its
// upload would authenticate with — the token, or in CI the forge's OIDC
// token — found the same way an upload finds it.

func runReport(args []string, stdout io.Writer, env envFunc, git gitFunc, doer httpDoer) error {
	cfg, err := config.LoadCLI()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	q := reportQuery{}
	fs.StringVar(&q.server, "server", cmp.Or(cfg.Server, defaultServer), "gocov server URL (or $GOCOV_SERVER)")
	fs.StringVar(&q.forge, "forge", "", "github, gitlab or bitbucket (default: auto-detect)")
	fs.StringVar(&q.repo, "repo", "", "repo slug workspace/repo (default: auto-detect)")
	fs.StringVar(&q.commit, "commit", "", "commit SHA (default: auto-detect; ignored with -branch)")
	fs.StringVar(&q.branch, "branch", "", "report the newest commit on this branch instead of one commit")
	fs.StringVar(&q.pr, "pr", "", "pull request id: read the commit as that pull request's build saw it (default: auto-detect; ignored with -branch)")
	fs.StringVar(&q.token, "token", cfg.Token, "upload token, for a private repo (or $GOCOV_TOKEN)")
	asJSON := fs.Bool("json", false, "print the server's JSON answer as is")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: gocov report [flags]")
	}
	body, err := fetchReport(q, env, git, doer)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err := stdout.Write(body)
		return err
	}
	var rep readapi.Report
	if err := json.Unmarshal(body, &rep); err != nil {
		return fmt.Errorf("decoding report: %w", err)
	}
	readapi.Print(stdout, &rep)
	return nil
}

// reportQuery names the report to read: empty fields are detected, and an
// empty token is looked for the way an upload looks for one.
type reportQuery struct {
	server, forge, repo, commit, branch, pr, token string
}

// fetchReport reads one report from the read API and returns its JSON
// body, or an error that says why there is none.
func fetchReport(q reportQuery, env envFunc, git gitFunc, doer httpDoer) ([]byte, error) {
	build := buildInfo{Repo: q.repo, Commit: q.commit, PRID: q.pr}
	if q.repo == "" || (q.commit == "" && q.branch == "") {
		build.fill(detectBuild(env, git, readGitHubEvent(env, os.ReadFile)))
	}
	if build.Repo == "" {
		return nil, errors.New("repo not detected: set -repo workspace/repo")
	}
	f := cmp.Or(q.forge, detectForge(env, git))
	if f == "" {
		return nil, errors.New("forge not detected: set -forge github, gitlab or bitbucket")
	}

	v := url.Values{}
	if q.branch != "" {
		v.Set("branch", q.branch)
	} else if build.Commit != "" {
		v.Set("commit", build.Commit)
		// In a PR's CI, the commit as the PR's build saw it: its diff and
		// verdict, even when the default branch built the commit too. A
		// PR that did not build it reads the commit as stored.
		if build.PRID != "" {
			v.Set("pr_id", build.PRID)
		}
	} else {
		return nil, errors.New("commit not detected: set -commit, or -branch for a branch's newest report")
	}
	segs := strings.Split(build.Repo, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	u := fmt.Sprintf("%s/api/v1/reports/%s/%s?%s", strings.TrimRight(q.server, "/"),
		url.PathEscape(f), strings.Join(segs, "/"), v.Encode())
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "gocov/"+version)
	// The upload's credential order: a token, else an OIDC token the CI
	// mints or hands over. None at all reads public reports only.
	cred, mintErr := q.token, error(nil)
	if cred == "" {
		var minted string
		minted, mintErr = mintGitHubOIDC(env, doer, q.server)
		cred = cmp.Or(minted, envOIDCToken(env))
	}
	if cred != "" {
		req.Header.Set("Authorization", "Bearer "+cred)
	}
	status, body, err := send(doer, req)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		why := "its reports are not public: set -token or $GOCOV_TOKEN to read a private repo"
		switch {
		case cred != "":
			why = "the credential is not for this repo and its reports are not public"
		case mintErr != nil:
			why = fmt.Sprintf("its reports are not public, and GitHub's OIDC token request failed (%v)", mintErr)
		}
		return nil, fmt.Errorf("no report for %s/%s (%s): it is not uploaded yet, or %s", f, build.Repo, v.Encode(), why)
	}
	if status != http.StatusOK {
		return nil, &serverError{code: status, msg: strings.TrimSpace(string(body))}
	}
	return body, nil
}

// detectForge names the forge the repo lives on: the CI the CLI runs in,
// else the host of the clone URL CircleCI passes its jobs or of the origin
// remote. "" when neither says, as on a self-managed GitLab — -forge
// answers that.
func detectForge(env envFunc, git gitFunc) string {
	switch {
	case env("GITHUB_ACTIONS") == "true":
		return forge.GitHub
	case env("BITBUCKET_REPO_FULL_NAME") != "":
		return forge.Bitbucket
	case env("GITLAB_CI") == "true":
		return forge.GitLab
	}
	// CIRCLE_* variables count only beside the CIRCLECI marker, as in
	// circleBuild. A git that fails answers "", which matches no host.
	var remote string
	if env("CIRCLECI") != "" {
		remote = env("CIRCLE_REPOSITORY_URL")
	}
	if remote == "" {
		remote, _ = git("remote", "get-url", "origin")
	}
	// Only the remote's host decides, never its path, and a subdomain counts:
	// the forges' SSH-over-443 hosts are ssh.github.com, altssh.gitlab.com
	// and altssh.bitbucket.org. The dot in front makes one suffix test
	// cover the domain itself and its subdomains, and not notgithub.com.
	switch host := "." + hostFromRemote(remote); {
	case strings.HasSuffix(host, ".github.com"):
		return forge.GitHub
	case strings.HasSuffix(host, ".gitlab.com"):
		return forge.GitLab
	case strings.HasSuffix(host, ".bitbucket.org"):
		return forge.Bitbucket
	}
	return ""
}
