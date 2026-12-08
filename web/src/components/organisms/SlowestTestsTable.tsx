import type { ReactNode } from "react";
import { Chip, Mono } from "@/components/atoms";
import { Card, SectionHeader } from "@/components/molecules";
import type { TestCaseRow, TestsView } from "@/lib/api/types";
import { duration, shortSha, testsSummary, timeAgo } from "@/lib/format";
import "./SlowestTestsTable.css";

const outcomeChip: Record<TestCaseRow["outcome"], ReactNode> = {
  passed: <Chip tone="good">Passed</Chip>,
  failed: <Chip tone="bad">Failed</Chip>,
  skipped: <Chip tone="plain">Skipped</Chip>,
};

/**
 * The slowest tests of a branch's latest tested commit, slowest first, with
 * how each ended. A commit with test results has at least one case — the
 * server refuses an upload without — so there is no empty table to draw. Names can run long (a parameterized test carries its
 * arguments), so they are cut to the column and kept whole in a tooltip.
 */
export function SlowestTestsTable({ tests, branch }: { tests: TestsView; branch: string }) {
  return (
    <section className="SlowestTestsTable stack stack-1">
      <SectionHeader title="Slowest tests">
        <span className="muted small">
          <Mono>{shortSha(tests.sha)}</Mono> on <Mono>{branch}</Mono> &middot; {testsSummary(tests)} &middot;{" "}
          {timeAgo(tests.at)}
        </span>
      </SectionHeader>
      <Card>
        <Card.Body flush>
          <table>
            <thead>
              <tr>
                <th>Test</th>
                <th>Result</th>
                <th className="num">Time</th>
              </tr>
            </thead>
            <tbody>
              {tests.slowest.map((test, i) => (
                // Names repeat (a retried or parameterized test), so the
                // rank is the key: the list is never reordered in place.
                <tr key={i}>
                  <td className="SlowestTestsTable__test">
                    <Mono className="SlowestTestsTable__name" title={test.name}>
                      {test.name}
                    </Mono>
                    {test.suite !== "" && (
                      <Mono className="SlowestTestsTable__suite muted" title={test.suite}>
                        {test.suite}
                      </Mono>
                    )}
                  </td>
                  <td>{outcomeChip[test.outcome]}</td>
                  <td className="num">{duration(test.duration_ms)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card.Body>
      </Card>
    </section>
  );
}
