import { render, screen } from "@testing-library/react";
import type { DashPoint } from "@/lib/api/types";
import { WorkspaceChart } from "./WorkspaceChart";

const points: DashPoint[] = [
  { date: "2026-11-14", coverage: 50, joined: [] },
  { date: "2026-11-15", coverage: 43.333, joined: ["billing"] },
  { date: "2026-11-16", coverage: 46.667, joined: [] },
];

test("the chart names its span and its latest figure", () => {
  render(<WorkspaceChart points={points} />);
  expect(
    screen.getByRole("img", { name: "Workspace coverage by day from 2026-11-14 to 2026-11-16, latest 46.7%" }),
  ).toBeInTheDocument();
});

test("every day says what it is, and the day a repository joined says so", () => {
  render(<WorkspaceChart points={points} />);
  expect(screen.getByText("2026-11-14 · 50.0%")).toBeInTheDocument();
  expect(screen.getByText("2026-11-15 · 43.3% · billing started counting")).toBeInTheDocument();
});

test("the joined day keeps its ring, and today its dot", () => {
  const { container } = render(<WorkspaceChart points={points} />);
  const days = container.querySelectorAll(".ChartFrame__column");
  expect(days).toHaveLength(3);
  expect(days[0]).toHaveClass("ChartFrame__column--hover");
  expect(days[1]).toHaveClass("ChartFrame__column--ring");
  expect(days[2]).toHaveClass("ChartFrame__column--dot");
});

test("fewer than two days draws nothing", () => {
  const { container } = render(<WorkspaceChart points={points.slice(0, 1)} />);
  expect(container).toBeEmptyDOMElement();
});
