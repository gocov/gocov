import { render, screen } from "@testing-library/react";
import { trendGeometry, type PlotPoint } from "@/lib/trend";
import { ChartFrame } from "./ChartFrame";

const points: PlotPoint[] = [
  { coverage: 72, date: "2026-08-01", label: "first" },
  { coverage: 68.5, date: "2026-08-03", label: "second" },
  { coverage: 82.3, date: "2026-08-05", label: "third" },
];

const draw = (minCoverage: number | null = null) =>
  render(<ChartFrame geo={trendGeometry(points, minCoverage)!} label="A chart" />);

test("the frame names the chart and labels its days, its range and its latest figure", () => {
  draw();
  expect(screen.getByRole("img", { name: "A chart" })).toBeInTheDocument();
  expect(screen.getByText("2026-08-01")).toBeInTheDocument();
  expect(screen.getByText("2026-08-05")).toBeInTheDocument();
  expect(screen.getByText("68.5%")).toBeInTheDocument();
  // The high gridline and the current label are both the last point.
  expect(screen.getAllByText("82.3%")).toHaveLength(2);
});

test("the gate minimum is drawn only when there is one", () => {
  const { unmount } = draw();
  expect(screen.queryByText(/^gate /)).not.toBeInTheDocument();
  unmount();

  draw(75);
  expect(screen.getByText("gate 75%")).toBeInTheDocument();
});

test("a point names itself and owns its column, inside the plot", () => {
  const geo = trendGeometry(points, null)!;
  const { container } = render(
    <ChartFrame geo={geo} label="A chart">
      {geo.marks.map((mark, i) => (
        <ChartFrame.Point key={mark.point.date} geo={geo} at={mark} label={mark.point.label} variant={i === 1 ? "bad" : "hover"} />
      ))}
    </ChartFrame>,
  );
  expect(screen.getByText("second")).toBeInTheDocument();

  const columns = container.querySelectorAll(".ChartFrame__column");
  expect(columns).toHaveLength(3);
  expect(columns[1]).toHaveClass("ChartFrame__column--bad");
  expect(columns[0]).toHaveClass("ChartFrame__column--hover");
  // The first column starts at the plot's edge, not half a step into the axis labels.
  const hits = container.querySelectorAll(".ChartFrame__hit");
  expect(Number(hits[0]?.getAttribute("x"))).toBe(geo.x0);
  expect(Number(hits[0]?.getAttribute("width"))).toBeCloseTo(geo.step / 2, 0);
});
