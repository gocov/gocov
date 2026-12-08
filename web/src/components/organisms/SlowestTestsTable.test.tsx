import { render, screen, within } from "@testing-library/react";
import type { TestsView } from "@/lib/api/types";
import { SlowestTestsTable } from "./SlowestTestsTable";

const tests: TestsView = {
  sha: "a1b2c3d4e5f67890",
  at: new Date().toISOString(),
  parts: 2,
  total: 1204,
  failed: 2,
  skipped: 3,
  slowest: [
    { suite: "checkout", name: "pays with a saved card", duration_ms: 125_000, outcome: "passed" },
    { suite: "github.com/acme/api/store", name: "TestMigrate/from_0031", duration_ms: 2400, outcome: "failed" },
    { suite: "", name: "test_later", duration_ms: 0, outcome: "skipped" },
  ],
};

const rows = () => screen.getAllByRole("row").slice(1);

test("tests are listed slowest first with how each ended and how long it took", () => {
  render(<SlowestTestsTable tests={tests} branch="main" />);
  expect(screen.getByRole("heading", { name: "Slowest tests" })).toBeInTheDocument();
  const [first, second, third] = rows();
  expect(within(first!).getByText("pays with a saved card")).toBeInTheDocument();
  expect(within(first!).getByText("checkout")).toBeInTheDocument();
  expect(within(first!).getByText("Passed")).toBeInTheDocument();
  expect(within(first!).getByText("2 min 5 s")).toBeInTheDocument();
  expect(within(second!).getByText("Failed")).toBeInTheDocument();
  expect(within(second!).getByText("2.4 s")).toBeInTheDocument();
  expect(within(third!).getByText("Skipped")).toBeInTheDocument();
});

test("the header names the commit, the branch and the run's totals", () => {
  render(<SlowestTestsTable tests={tests} branch="main" />);
  const aside = screen.getByText(/1,204 tests/);
  expect(aside).toHaveTextContent("a1b2c3d4e5f6 on main · 1,204 tests, 2 failed, 3 skipped, 2 parts · just now");
});

test("a long name is kept whole in its tooltip", () => {
  render(<SlowestTestsTable tests={tests} branch="main" />);
  expect(screen.getByText("TestMigrate/from_0031")).toHaveAttribute("title", "TestMigrate/from_0031");
  expect(screen.getByText("github.com/acme/api/store")).toHaveAttribute("title", "github.com/acme/api/store");
});

test("a suite-less test shows its name alone", () => {
  render(<SlowestTestsTable tests={{ ...tests, slowest: [tests.slowest[2]!] }} branch="main" />);
  const [row] = rows();
  expect(within(row!).getAllByRole("cell")[0]).toHaveTextContent(/^test_later$/);
});
