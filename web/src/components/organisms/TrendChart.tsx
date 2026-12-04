import { useMemo } from "react";
import { Link } from "react-router";
import { ChartFrame } from "@/components/molecules";
import type { TrendPoint } from "@/lib/api/types";
import { trendGeometry, uploadPoints } from "@/lib/trend";
import { routes } from "@/lib/urls";

/**
 * Total coverage over a branch's recent commits, drawn like the workspace's:
 * the line, the series' high and low, and the gate minimum dashed across
 * when the repo has one. Every upload's column links to it and names it on
 * hover; the ones that failed the gate stay marked in the bad colour, and
 * the latest with a dot. Fewer than two points draws nothing — the page
 * omits the section instead.
 */
export function TrendChart({
  points,
  branch,
  minCoverage,
}: {
  points: TrendPoint[];
  branch: string;
  minCoverage: number | null;
}) {
  const geo = useMemo(() => trendGeometry(uploadPoints(points), minCoverage), [points, minCoverage]);
  if (geo === null) return null;

  const last = geo.marks.length - 1;
  return (
    // Named for the docs screenshots, which wait for it.
    <ChartFrame geo={geo} className="TrendChart" label={`Coverage trend on ${branch}, latest ${geo.current.label}`}>
      {geo.marks.map((mark, i) => (
        <Link
          key={`${mark.point.upload_id}-${i}`}
          to={routes.upload(mark.point.upload_id)}
          aria-label={mark.point.label}
        >
          <ChartFrame.Point
            geo={geo}
            at={mark}
            label={mark.point.label}
            variant={mark.point.gate_failed ? "bad" : i === last ? "dot" : "hover"}
          />
        </Link>
      ))}
    </ChartFrame>
  );
}
