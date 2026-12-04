// The coverage charts' geometry, ported from newTrendView in
// internal/server/trend.go so the SPA plots the same shape the server-
// rendered page did. Pure: the components only place these coordinates.
// Both charts plot the same thing, a coverage figure over time: a repo's per
// upload, a workspace's per day; each says what a point reads as.

import type { DashPoint, TrendPoint } from "./api/types";
import { pct, round1, shortSha, sig4 } from "./format";

/** How far left of the last point the current-value label can reach, in viewBox units. */
const LABEL_REACH = 64;
const W = 800;
const H = 160;
const PAD_L = 46;
const PAD_R = 14;
const PAD_T = 12;
const PAD_B = 24;

/** A point as a chart plots it: its figure, its day, and what it reads as. */
export interface PlotPoint {
  coverage: number;
  /** YYYY-MM-DD */
  date: string;
  label: string;
}

/** A point placed on the canvas, carrying the point it plots. */
export interface TrendMark<P extends PlotPoint = PlotPoint> {
  x: number;
  y: number;
  point: P;
}

/** A labelled horizontal line: the series min and max, or the gate minimum. */
export interface TrendLine {
  y: number;
  label: string;
}

export interface TrendGeometry<P extends PlotPoint = PlotPoint> {
  w: number;
  h: number;
  /** The plot's left and right edge: lines and axis labels hang off these. */
  x0: number;
  x1: number;
  /** The polyline through every point. */
  path: string;
  /** The polyline closed down to the plot's floor, to fill under it. */
  area: string;
  marks: TrendMark<P>[];
  /** How far apart neighbouring points sit: the width each one owns. */
  step: number;
  grid: TrendLine[];
  /** The gate minimum, drawn dashed; null when the repo has no minimum. */
  threshold: TrendLine | null;
  /** The latest value, labelled at the last point. */
  current: { x: number; y: number; label: string };
  firstDate: string;
  lastDate: string;
}

const day = (iso: string) => iso.slice(0, 10);

/** Whether a series makes a chart: a single point is no line. */
export const plottable = (points: readonly unknown[]) => points.length > 1;

/** A branch's uploads, oldest first (the API already drops PR reports). */
export const uploadPoints = (points: TrendPoint[]): (TrendPoint & PlotPoint)[] =>
  points.map((p) => ({
    ...p,
    date: day(p.at),
    label: `${day(p.at)} · ${pct(p.coverage)} · ${shortSha(p.sha)}`,
  }));

/** A workspace's days, oldest first, naming the repositories that joined on one. */
export const dayPoints = (points: DashPoint[]): (DashPoint & PlotPoint)[] =>
  points.map((p) => ({
    ...p,
    label:
      `${p.date} · ${pct(p.coverage)}` +
      (p.joined.length === 0 ? "" : ` · ${p.joined.join(", ")} started counting`),
  }));

/**
 * The chart for a series of points, oldest first. Fewer than two points
 * returns null — the page then omits the chart. A gate minimum widens the
 * plotted range so its line always lands on the canvas, while the grid labels
 * keep reading the series min and max, so the gate reads as a reference and
 * not as a data point.
 */
export function trendGeometry<P extends PlotPoint>(points: P[], minCoverage: number | null): TrendGeometry<P> | null {
  const first = points[0];
  const last = points[points.length - 1];
  if (!plottable(points) || first === undefined || last === undefined) return null;

  // Y auto-scales to the data's range with padding, not 0–100: a 72–78%
  // story must not flatline. Clamped, so the padding never invents an
  // impossible percentage.
  const values = points.map((p) => p.coverage);
  const lo = Math.min(...values);
  const hi = Math.max(...values);
  const pad = Math.max((hi - lo) * 0.1, 0.5);
  let yLo = Math.max(0, lo - pad);
  let yHi = Math.min(100, hi + pad);
  if (minCoverage !== null) {
    yLo = Math.min(yLo, Math.max(0, minCoverage));
    yHi = Math.max(yHi, Math.min(100, minCoverage));
  }
  const span = yHi - yLo || 1;

  const plotW = W - PAD_L - PAD_R;
  const plotH = H - PAD_T - PAD_B;
  const step = plotW / (points.length - 1);
  const x = (i: number) => round1(PAD_L + step * i);
  const y = (value: number) => round1(PAD_T + (plotH * (yHi - value)) / span);

  const marks: TrendMark<P>[] = points.map((p, i) => ({ x: x(i), y: y(p.coverage), point: p }));
  const path = marks.map((m, i) => `${i === 0 ? "M" : " L"}${m.x} ${m.y}`).join("");
  const floor = H - PAD_B;

  const grid: TrendLine[] = [{ y: y(hi), label: pct(hi) }];
  if (lo !== hi) grid.push({ y: y(lo), label: pct(lo) });

  const lastMark = marks[marks.length - 1] as TrendMark<P>;
  // The label is right-aligned at the last point, so it stretches back over
  // the points just before it: clear the highest of those, not only the last
  // one — a peak on the second-to-last upload used to sit under the text.
  // When that would leave the canvas, it goes below the lowest of them.
  const under = marks.filter((m) => m.x >= lastMark.x - LABEL_REACH);
  const top = Math.min(...under.map((m) => m.y));
  const labelY = top - 9 < 11 ? Math.max(...under.map((m) => m.y)) + 18 : top - 9;

  return {
    w: W,
    h: H,
    x0: PAD_L,
    x1: W - PAD_R,
    path,
    area: `${path} L${W - PAD_R} ${floor} L${PAD_L} ${floor} Z`,
    marks,
    step: round1(step),
    grid,
    threshold: minCoverage === null ? null : { y: y(minCoverage), label: `gate ${sig4(minCoverage)}%` },
    current: { x: lastMark.x, y: labelY, label: pct(last.coverage) },
    firstDate: first.date,
    lastDate: last.date,
  };
}
