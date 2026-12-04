import type { ReactNode } from "react";
import type { TrendGeometry } from "@/lib/trend";
import "./ChartFrame.css";

/**
 * One point of a chart, and the column of the plot around it: hovering
 * anywhere in the column shows the point and names it. Unhovered, a point
 * is drawn only when it has something to say — `dot` always (the latest),
 * `ring` as an open ring (a change that is not the tests'), `bad` in the bad
 * colour (a failed gate) — so the line reads on its own.
 */
function ChartPoint({
  geo,
  at,
  label,
  variant = "hover",
}: {
  geo: TrendGeometry;
  at: { x: number; y: number };
  label: string;
  variant?: "hover" | "dot" | "ring" | "bad";
}) {
  // Kept inside the plot: the axis labels are not a point's.
  const left = Math.max(geo.x0, at.x - geo.step / 2);
  const right = Math.min(geo.x1, at.x + geo.step / 2);
  return (
    <g className={`ChartFrame__column ChartFrame__column--${variant}`}>
      <title>{label}</title>
      <rect className="ChartFrame__hit" x={left} y={0} width={right - left} height={geo.h} />
      <circle className="ChartFrame__point" cx={at.x} cy={at.y} r={variant === "ring" ? 4.5 : 3.5} />
    </g>
  );
}

/**
 * What every coverage chart draws, given its geometry: the line, filled
 * under, the series' high and low as labelled hairlines, the gate minimum
 * dashed when there is one, the first and last day below the plot and the
 * latest figure at the last point. Its points are the children's, each a
 * `ChartFrame.Point`: each chart says what a point is and what it does.
 */
function ChartFrameRoot({
  geo,
  label,
  className,
  children,
}: {
  geo: TrendGeometry;
  /** The chart's accessible name. */
  label: string;
  className?: string;
  children?: ReactNode;
}) {
  return (
    <svg
      className={["ChartFrame", className].filter(Boolean).join(" ")}
      viewBox={`0 0 ${geo.w} ${geo.h}`}
      width="100%"
      role="img"
      aria-label={label}
    >
      <path className="ChartFrame__area" d={geo.area} />
      {geo.threshold !== null && (
        <>
          <line className="ChartFrame__thresh" x1={geo.x0} y1={geo.threshold.y} x2={geo.x1} y2={geo.threshold.y} />
          <text className="ChartFrame__label" x={geo.x1} y={geo.threshold.y} dy={-5} textAnchor="end">
            {geo.threshold.label}
          </text>
        </>
      )}
      {geo.grid.map((line) => (
        <g key={line.label}>
          <line className="ChartFrame__grid" x1={geo.x0} y1={line.y} x2={geo.x1} y2={line.y} />
          <text className="ChartFrame__label" x={geo.x0} dx={-6} y={line.y} textAnchor="end" dominantBaseline="middle">
            {line.label}
          </text>
        </g>
      ))}
      <path className="ChartFrame__line" d={geo.path} />
      {children}
      <text className="ChartFrame__label ChartFrame__label--current" x={geo.current.x} y={geo.current.y} textAnchor="end">
        {geo.current.label}
      </text>
      <text className="ChartFrame__label" x={geo.x0} y={geo.h} dy={-6}>
        {geo.firstDate}
      </text>
      <text className="ChartFrame__label" x={geo.x1} y={geo.h} dy={-6} textAnchor="end">
        {geo.lastDate}
      </text>
    </svg>
  );
}

export const ChartFrame = Object.assign(ChartFrameRoot, { Point: ChartPoint });
