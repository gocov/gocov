import { useMemo } from "react";
import { ChartFrame } from "@/components/molecules";
import type { DashPoint } from "@/lib/api/types";
import { dayPoints, trendGeometry } from "@/lib/trend";

/**
 * A workspace's coverage figure day by day. Each day names itself on hover;
 * a ring stays on every day a repository started counting, since the line
 * moves there for a reason no test explains, and a dot on today. Fewer than
 * two days draws nothing.
 */
export function WorkspaceChart({ points }: { points: DashPoint[] }) {
  const geo = useMemo(() => trendGeometry(dayPoints(points), null), [points]);
  if (geo === null) return null;

  const last = geo.marks.length - 1;
  return (
    <ChartFrame
      geo={geo}
      label={`Workspace coverage by day from ${geo.firstDate} to ${geo.lastDate}, latest ${geo.current.label}`}
    >
      {geo.marks.map((mark, i) => (
        <ChartFrame.Point
          key={mark.point.date}
          geo={geo}
          at={mark}
          label={mark.point.label}
          variant={mark.point.joined.length > 0 ? "ring" : i === last ? "dot" : "hover"}
        />
      ))}
    </ChartFrame>
  );
}
