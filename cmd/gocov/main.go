// gocov is the coverage uploader CLI, run inside CI:
//
//	gocov upload [flags] coverage.out
//
// with several files of one format when a step leaves more than one
// report, which become one upload:
//
//	gocov upload [flags] cover/unit.out cover/integration.out
//
// sends a step's JUnit XML test reports, whose slowest tests the repo page
// lists:
//
//	gocov upload-tests [flags] junit.xml
//
// and reads a commit's report back, for a person or an agent:
//
//	gocov report [flags]
//
// or serves that report to an MCP client over stdio:
//
//	gocov mcp [flags]
//
// Repo, commit, branch and PR id are auto-detected from Bitbucket Pipelines
// or GitHub Actions environment variables, falling back to git. The token
// comes from GOCOV_TOKEN or -token; the server defaults to the hosted
// service (see defaultServer) and only needs -server / $GOCOV_SERVER when
// self-hosting.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gocov/gocov/internal/hosted"
	"github.com/gocov/gocov/internal/ignore"
	"github.com/gocov/gocov/internal/profile"
	"github.com/gocov/gocov/internal/readapi"
)

// version is stamped by the release build via -ldflags "-X main.version=...".
var version = "dev"

// defaultServer is the server used when neither -server nor $GOCOV_SERVER
// is given, so hosted users only supply a token. Self-hosters point at
// their own instance via -server or $GOCOV_SERVER.
var defaultServer = hosted.DefaultServer

// exitGateFailed is the exit status of an upload that landed and whose
// commit then failed its coverage gate, under -fail-on-gate. Not 1: that
// is every other error, and a CI wrapper has to tell the two apart. Not 2:
// the flag package exits with that on a bad upload flag, as the Go runtime
// does on a panic. docs/cli.md gives the number to pipelines to branch on,
// so it does not change.
const exitGateFailed = 3

// errGateFailed marks the error run returns for the exitGateFailed case;
// the server's reasons follow it in the message. The words are the CLI's
// own, so the line docs/cli.md quotes, "gocov: coverage gate failed: …",
// does not hang on how the server words its verdict.
var errGateFailed = errors.New("coverage gate failed")

// exitGateUnchecked is the exit status, under -fail-on-gate, of a
// secret-less upload that did not land: its gate went unchecked. Not 1, so
// a wrapper can still let it pass where a refusal is expected, as on a
// fork's pull request.
const exitGateUnchecked = 4

// errGateUnchecked marks the error run returns for the exitGateUnchecked
// case. The line that says why the upload did not land is already printed.
var errGateUnchecked = errors.New("coverage gate not checked: the upload did not land")

func main() {
	err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "gocov:", err)
	}
	os.Exit(exitStatus(err))
}

// exitStatus is the process's exit status for what run returned: 0 for no
// error, exitGateFailed for a failed gate, exitGateUnchecked for one that
// could not be checked, 1 for everything else.
func exitStatus(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errGateFailed):
		return exitGateFailed
	case errors.Is(err, errGateUnchecked):
		return exitGateUnchecked
	}
	return 1
}

func run(args []string) error {
	if len(args) == 1 && args[0] == "version" {
		fmt.Println("gocov", version)
		return nil
	}
	if len(args) > 0 && args[0] == "report" {
		return runReport(args[1:], os.Stdout, osEnv, runGit, defaultHTTPDoer)
	}
	if len(args) > 0 && args[0] == "mcp" {
		return runMCP(args[1:], os.Stdin, os.Stdout, osEnv, runGit, defaultHTTPDoer)
	}
	if len(args) > 0 && args[0] == "upload-tests" {
		return runUploadTests(args[1:], os.Stdout)
	}
	if len(args) == 0 || args[0] != "upload" {
		return errors.New("usage: gocov upload [flags] <coverage file>... | gocov upload-tests [flags] <junit.xml>... | gocov report [flags] | gocov mcp [flags] | gocov version")
	}

	cmd, err := newUploadCommand("upload", "coverage file", "usage: gocov upload [flags] <coverage file>...",
		"coverage (e.g. backend, frontend)")
	if err != nil {
		return err
	}
	fs := cmd.fs
	format := fs.String("format", "", "coverage profile format: "+strings.Join(profile.Names(), ", ")+" (default: detect from content)")
	pathPrefix := fs.String("path-prefix", "", "prefix mapping profile paths to repo paths, e.g. the Go module path (default: from go.mod for Go, the checkout directory for OpenCover and xccov)")
	ignorePats := patternList{patterns: ignore.Parse(cmd.cfg.Ignore)}
	fs.Var(&ignorePats, "ignore", "leave files matching this pattern out of the report, e.g. 'cmd/preview/**' or '*_mock.go'; repeatable or comma-separated (or $GOCOV_IGNORE)")
	failOnGate := fs.Bool("fail-on-gate", false, fmt.Sprintf("exit with status %d when the coverage gate fails, and %d when an upload sent without a token does not land (other failed uploads exit 1)", exitGateFailed, exitGateUnchecked))
	paths, err := cmd.parse(args[1:])
	if err != nil {
		return err
	}
	if err := ignore.Validate(ignorePats.patterns); err != nil {
		return err
	}
	cred, mode, build, err := cmd.resolve()
	if err != nil {
		return err
	}

	profiles, resolvedFormat, prefix, err := loadProfiles(paths, *format, *pathPrefix, "go.mod", runGit, os.Stderr)
	if err != nil {
		return err
	}

	resp, err := upload(uploadRequest{
		Server:       *cmd.server,
		credentials:  cred,
		Format:       resolvedFormat,
		PathPrefix:   prefix,
		Part:         *cmd.part,
		Ignore:       ignorePats.patterns,
		Profiles:     profiles,
		Uploader:     "gocov " + version,
		UploaderKind: cmd.cfg.Kind(),
		Build:        build,
		Meta:         detectMeta(osEnv, runGit, build.Commit),
	})
	if se, ok := errors.AsType[*serverError](err); ok && len(profiles) > 1 && se.missingProfile() {
		err = errors.New("this server takes one coverage file per upload (it is older than this CLI): upload each file with its own -part, or upgrade the server")
	}
	if err != nil {
		if !reportSecretLess(mode, "upload", err) {
			return err
		}
		// The build stays green — unless the step was asked to be the
		// gate, which it then did not check.
		if *failOnGate {
			return errGateUnchecked
		}
		return nil
	}

	printResult(os.Stdout, resp)
	if reasons, failed := resp.gateFailure(); *failOnGate && failed {
		if reasons == "" {
			return errGateFailed
		}
		return fmt.Errorf("%w: %s", errGateFailed, reasons)
	}
	return nil
}

// plural is the noun for n of a thing.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// printResult writes the upload's outcome to the CI log, one line per
// fact the server reported.
func printResult(w io.Writer, resp *uploadResponse) {
	// The totals are the commit's merged report, not this upload's. With
	// one default part the two are the same; with named parts, say which
	// parts the figure covers so a total read before the last part lands
	// isn't mistaken for the commit's.
	parted := resp.Part != "" && !(resp.Part == "default" && len(resp.Parts) <= 1)
	if resp.Files > 1 {
		fmt.Fprintf(w, "merged %d files into one report\n", resp.Files)
	}
	if parted {
		fmt.Fprintf(w, "uploaded part: %s\n", resp.Part)
		fmt.Fprintf(w, "commit coverage: %.1f%% (%d/%d statements)", resp.TotalPct, resp.CoveredStmts, resp.TotalStmts)
	} else {
		fmt.Fprintf(w, "uploaded: %.1f%% (%d/%d statements)", resp.TotalPct, resp.CoveredStmts, resp.TotalStmts)
	}
	if resp.DeltaPct != nil {
		fmt.Fprintf(w, ", delta %+.1f%%", *resp.DeltaPct)
	}
	fmt.Fprintln(w)
	if parted && len(resp.Parts) > 0 {
		fmt.Fprintf(w, "merged from %d %s so far: %s\n", len(resp.Parts), plural(len(resp.Parts), "part", "parts"), strings.Join(resp.Parts, ", "))
	}
	// A carried part is an earlier commit's measurement standing in for a
	// job this commit did not run; name where each came from.
	if len(resp.Carried) > 0 {
		from := make([]string, len(resp.Carried))
		for i, c := range resp.Carried {
			from[i] = c.Part + " from " + readapi.Short(c.Commit)
		}
		fmt.Fprintf(w, "carried forward: %s\n", strings.Join(from, ", "))
	}
	for _, warning := range resp.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warning)
	}
	if resp.RepoCreated {
		fmt.Fprintln(w, "repo registered on first upload")
	}
	switch n := resp.IgnoredFiles; {
	case n == 1:
		fmt.Fprintln(w, "ignored: 1 file")
	case n > 1:
		fmt.Fprintf(w, "ignored: %d files\n", n)
	}
	if resp.DiffPct != nil && resp.DiffCoveredLines != nil && resp.DiffTotalLines != nil {
		fmt.Fprintf(w, "diff coverage: %.1f%% (%d/%d changed lines)\n",
			*resp.DiffPct, *resp.DiffCoveredLines, *resp.DiffTotalLines)
	} else if resp.DiffStatus != "" {
		fmt.Fprintf(w, "diff coverage: %s\n", resp.DiffStatus)
	}
	fmt.Fprintf(w, "build status: %s\n", resp.BuildStatus)
	if resp.CodeInsights != "" { // empty when talking to an older server
		fmt.Fprintf(w, "code insights: %s\n", resp.CodeInsights)
	}
	if resp.PRComment != "" {
		fmt.Fprintf(w, "pr comment: %s\n", resp.PRComment)
	}
	if resp.Gate != "" {
		fmt.Fprintf(w, "gate: %s\n", resp.Gate)
	}
}

func osEnv(key string) string { return os.Getenv(key) }

// patternList is the -ignore flag: repeatable, each value one pattern or a
// comma-separated list. It starts out holding $GOCOV_IGNORE; the first
// -ignore on the command line replaces that rather than adding to it, so
// the flag wins over the environment like every other flag.
type patternList struct {
	patterns []string
	fromFlag bool
}

func (l *patternList) String() string { return strings.Join(l.patterns, ",") }

func (l *patternList) Set(v string) error {
	if !l.fromFlag {
		l.patterns, l.fromFlag = nil, true
	}
	l.patterns = append(l.patterns, ignore.Parse(v)...)
	return nil
}
