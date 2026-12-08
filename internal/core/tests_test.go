package core

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gocov/gocov/internal/junit"
	"github.com/gocov/gocov/internal/store"
)

func TestAcceptTests(t *testing.T) {
	p, st, repo := newPipeline(t, store.Gate{})
	ctx := t.Context()

	longName := strings.Repeat("é", maxTestNameBytes) // two bytes each
	run, err := p.AcceptTests(ctx, TestSubmission{
		Repo: repo, Commit: "c1", Branch: "main", Part: "unit",
		Meta: store.UploadMeta{Uploader: "gocov v1"},
		Reports: []TestReport{
			{Name: "unit.xml", Data: []byte(`<testsuite name="pkg">
				<testcase classname="pkg" name="TestFast" time="0.001"/>
				<testcase classname="pkg" name="TestTable/case&#10;two	tabs" time="2.5"><failure message="  want 2  ">trace</failure></testcase>
				<testcase classname="pkg" name="TestSkip"><skipped message="not on CI"/></testcase>
			</testsuite>`)},
			{Name: "more.xml", Data: []byte(`<testsuites><testsuite><testcase classname="other" name="` + longName + `" time="1"/></testsuite></testsuites>`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Cases != 4 || run.Failed != 1 || run.Skipped != 1 || run.Branch != "main" || run.Part != "unit" {
		t.Errorf("run = %+v, want 4 cases (1 failed, 1 skipped) on main, part unit", run)
	}

	snap, err := st.SlowestTests(ctx, repo.ID, "main", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.TestCase{
		// Line breaks and tabs fold into spaces; the message is trimmed.
		{Suite: "pkg", Name: "TestTable/case two tabs", Duration: 2500 * time.Millisecond, Outcome: store.TestFailed, Message: "want 2"},
		// Clipped to the byte limit without splitting a character.
		{Suite: "other", Name: longName[:maxTestNameBytes], Duration: time.Second, Outcome: store.TestPassed},
		{Suite: "pkg", Name: "TestFast", Duration: time.Millisecond, Outcome: store.TestPassed},
		// A skipped case keeps no message.
		{Suite: "pkg", Name: "TestSkip", Outcome: store.TestSkipped},
	}
	if len(snap.Slowest) != len(want) {
		t.Fatalf("stored %d cases, want %d: %+v", len(snap.Slowest), len(want), snap.Slowest)
	}
	for i := range want {
		if snap.Slowest[i] != want[i] {
			t.Errorf("case %d = %+v, want %+v", i, snap.Slowest[i], want[i])
		}
	}

	// Test results are not coverage: nothing was uploaded or merged.
	if ups, err := st.ListUploads(ctx, repo.ID, 0, 0); err != nil || len(ups) != 0 {
		t.Errorf("uploads after a test-results upload = %d (%v), want none", len(ups), err)
	}
	if _, err := st.CommitReport(ctx, repo.ID, "c1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("commit report after a test-results upload: %v, want ErrNotFound", err)
	}
}

func TestAcceptTestsCircleCIDefaultBranchIsNoPR(t *testing.T) {
	p, _, repo := newPipeline(t, store.Gate{})
	run, err := p.AcceptTests(t.Context(), TestSubmission{
		Repo: repo, Commit: "c1", Branch: "main", PRID: "12", Part: "default",
		Meta:    store.UploadMeta{CIProvider: "circleci"},
		Reports: []TestReport{{Name: "r.xml", Data: []byte(`<testsuite><testcase name="a"/></testsuite>`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.PRID != "" {
		t.Errorf("PRID = %q, want none: CircleCI reports a default-branch build with its PR's number", run.PRID)
	}
}

func TestAcceptTestsRefuses(t *testing.T) {
	many := "<testsuite>" + strings.Repeat(`<testcase name="a"/>`, MaxTestCases/2+1) + "</testsuite>"
	tests := []struct {
		name     string
		reports  []TestReport
		wantErr  error
		wantFile string // the TestReportError's file, when one
	}{
		{
			name:    "no cases",
			reports: []TestReport{{Name: "a.xml", Data: []byte(`<testsuites><testsuite tests="0"/></testsuites>`)}},
			wantErr: ErrNoTestCases,
		},
		{
			name: "a coverage report",
			reports: []TestReport{
				{Name: "ok.xml", Data: []byte(`<testsuite><testcase name="a"/></testsuite>`)},
				{Name: "coverage.xml", Data: []byte(`<coverage/>`)},
			},
			wantErr: junit.ErrNotJUnit, wantFile: "coverage.xml",
		},
		{
			name:    "over the cap across files",
			reports: []TestReport{{Name: "1.xml", Data: []byte(many)}, {Name: "2.xml", Data: []byte(many)}},
			wantErr: junit.ErrTooManyCases, wantFile: "2.xml",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, st, repo := newPipeline(t, store.Gate{})
			_, err := p.AcceptTests(t.Context(), TestSubmission{Repo: repo, Commit: "c1", Branch: "main", Part: "default", Reports: tt.reports})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("AcceptTests error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantFile != "" {
				re, ok := errors.AsType[*TestReportError](err)
				if !ok || re.File != tt.wantFile {
					t.Errorf("error = %v, want a TestReportError for %s", err, tt.wantFile)
				}
			}
			if _, err := st.SlowestTests(t.Context(), repo.ID, "main", 1); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a refused upload stored results: %v", err)
			}
		})
	}
}
