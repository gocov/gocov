package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/gocov/gocov/internal/config"
)

// uploadCommand is what the upload commands (upload, upload-tests) share:
// the configuration, which only supplies flag defaults (internal/config),
// and the flags that say where an upload goes and which commit and part it
// is of. Each command registers the flags of its own on fs.
type uploadCommand struct {
	cfg   config.CLI
	fs    *flag.FlagSet
	noun  string // what the command's files are, for messages
	usage string

	server, token, repo, commit, branch, pr, part *string
}

// newUploadCommand loads the configuration and registers the shared flags.
// slice says what a part of the command's uploads is a slice of, with
// examples, for -part's help.
func newUploadCommand(name, noun, usage, slice string) (*uploadCommand, error) {
	cfg, err := config.LoadCLI()
	if err != nil {
		return nil, err
	}
	cfg.Server = cmp.Or(cfg.Server, defaultServer)
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	return &uploadCommand{
		cfg:    cfg,
		fs:     fs,
		noun:   noun,
		usage:  usage,
		server: fs.String("server", cfg.Server, "gocov server URL (or $GOCOV_SERVER)"),
		token:  fs.String("token", cfg.Token, "per-repo upload token (or $GOCOV_TOKEN)"),
		repo:   fs.String("repo", "", "repo slug workspace/repo (default: auto-detect)"),
		commit: fs.String("commit", "", "commit SHA (default: auto-detect)"),
		branch: fs.String("branch", "", "branch name (default: auto-detect)"),
		pr:     fs.String("pr", "", "pull request id (default: auto-detect)"),
		part:   fs.String("part", cfg.Part, "name this slice of the commit's "+slice+" when uploading from separate CI jobs (or $GOCOV_PART)"),
	}, nil
}

// parse parses the command's arguments and returns the files they name.
func (c *uploadCommand) parse(args []string) ([]string, error) {
	if err := c.fs.Parse(args); err != nil {
		return nil, err
	}
	if c.fs.NArg() == 0 {
		return nil, errors.New(c.usage)
	}
	// Flag parsing stops at the first file, so a flag behind it would be
	// opened as one more file.
	for _, arg := range c.fs.Args()[1:] {
		if strings.HasPrefix(arg, "-") {
			return nil, fmt.Errorf("%s comes after a %s: flags go before the files (a file of that name is ./%s)", arg, c.noun, arg)
		}
	}
	return c.fs.Args(), nil
}

// resolve settles who sends the upload (resolveCredentials) and which
// build it is of. Flags win over detection: they are the base, and
// detection only answers what they left open.
func (c *uploadCommand) resolve() (cred credentials, mode string, build buildInfo, err error) {
	if *c.server == "" {
		return cred, "", build, errors.New("server URL required: set -server or $GOCOV_SERVER")
	}
	// The Actions event payload feeds both the tokenless run identity and
	// build detection; read it once.
	ghEvent := readGitHubEvent(osEnv, os.ReadFile)
	if cred, mode, err = resolveCredentials(*c.token, *c.server, ghEvent); err != nil {
		return cred, "", build, err
	}
	build = buildInfo{Repo: *c.repo, Commit: *c.commit, Branch: *c.branch, PRID: *c.pr}
	build.fill(detectBuild(osEnv, runGit, ghEvent))
	if build.Commit == "" {
		return cred, "", build, errors.New("could not detect commit SHA: pass -commit")
	}
	return cred, mode, build, nil
}

// reportSecretLess reports an upload sent without a token (mode is "OIDC"
// or "tokenless") that did not land, and returns true: a secret-less build
// must never break over the upload's plumbing, so it gets one readable
// line with the server's reason and the caller exits 0. An upload sent
// with a token is left to fail the build, and false returned.
func reportSecretLess(mode, what string, err error) bool {
	if mode == "" {
		return false
	}
	verb := "failed"
	if _, ok := errors.AsType[*serverError](err); ok {
		verb = "rejected"
	}
	fmt.Fprintf(os.Stderr, "gocov: %s %s %s — %v\n", mode, what, verb, err)
	return true
}

// resolveCredentials decides how an upload authenticates. Auth precedence
// when no -token/$GOCOV_TOKEN is given (so existing token users are never
// affected): mint a forge OIDC identity token if the workflow granted the
// id-token permission, else fall back to tokenless fork-PR mode (a GitHub
// Actions pull_request run the server verifies through the App), else
// error. OIDC removes the pasted secret for a repo's own push and
// same-repo PR builds; tokenless covers the fork PR that has no secret and
// no id-token at all.
//
// mode names the secret-less auth mode in use — "OIDC" or "tokenless" —
// and stays empty when a token is sent, which is what decides whether a
// refused upload fails the build.
func resolveCredentials(token, server string, ghEvent githubEvent) (cred credentials, mode string, err error) {
	if token != "" {
		return credentials{Token: token}, "", nil
	}
	minted, mintErr := mintGitHubOIDC(osEnv, defaultHTTPDoer, server)
	if mintErr != nil {
		// The id-token permission was present but the request failed.
		// Report it and fall through to the next auth mode; if none
		// applies the upload errors below and says why.
		fmt.Fprintf(os.Stderr, "gocov: OIDC token request failed: %v\n", mintErr)
	}
	// Bitbucket and GitLab hand their OIDC token to the job through the
	// environment directly (no request to make), so it is a read, not a
	// mint.
	if cred.OIDCToken = cmp.Or(minted, envOIDCToken(osEnv)); cred.OIDCToken != "" {
		return cred, "OIDC", nil
	}
	cred.Run = detectGitHubRun(osEnv, ghEvent)
	if !cred.Run.tokenlessEligible() {
		// The permission is there and the request failed: telling the
		// user to grant it would send them the wrong way.
		if mintErr != nil {
			return cred, "", fmt.Errorf("no upload credential: the id-token permission is set but GitHub's OIDC token request failed (%w); re-run the job, or set -token or $GOCOV_TOKEN", mintErr)
		}
		return cred, "", errors.New("no upload credential: set -token or $GOCOV_TOKEN, or enable OIDC " +
			"(GitHub Actions: grant permissions id-token: write; GitLab CI: an id_tokens entry named GOCOV_ID_TOKEN; " +
			"Bitbucket Pipelines: oidc.audiences with the server URL)")
	}
	return cred, "tokenless", nil
}
