import { useEffect, useRef, useState } from "react";
import { Link, useLocation, useSearchParams } from "react-router";
import { Chip, CoverageBar, Delta, Mono, Select, Sparkline, TextInput } from "@/components/atoms";
import { Card, EmptyState, SegmentedControl, Toolbar } from "@/components/molecules";
import type { DashRepo } from "@/lib/api/types";
import { repoCounts, visibleRepos, type RepoFilter, type RepoSort } from "@/lib/dashboard";
import { timeAgo } from "@/lib/format";
import { routes } from "@/lib/urls";
import "./ReposTable.css";

const filterLabels: { value: RepoFilter; label: string }[] = [
  { value: "all", label: "All" },
  { value: "failing", label: "Failing" },
  { value: "stale", label: "Stale" },
  { value: "nogate", label: "No gate" },
];

const sortLabels: { value: RepoSort; label: string }[] = [
  { value: "cov", label: "Sort: lowest coverage" },
  { value: "drop", label: "Sort: biggest drop" },
  { value: "recent", label: "Sort: recently uploaded" },
  { value: "name", label: "Sort: name" },
];

const isSort = (v: string): v is RepoSort => sortLabels.some((s) => s.value === v);
const isFilter = (v: string | null): v is RepoFilter => filterLabels.some((f) => f.value === v);

/** The gate cell: a state, or the way to set one where the viewer has settings to set it in. */
function GateCell({ repo, settings }: { repo: DashRepo; settings: boolean }) {
  return (
    <span className="ReposTable__gate">
      {repo.gate === "pass" && <Chip tone="good">Passing</Chip>}
      {repo.gate === "fail" && <Chip tone="bad">Failing</Chip>}
      {repo.gate === "none" &&
        (settings ? (
          <Link className="ReposTable__setGate" to={routes.repoSettings(repo.forge, repo.slug)}>
            Set a gate
          </Link>
        ) : (
          <Chip tone="neutral">No gate</Chip>
        ))}
      {repo.stale && <Chip tone="warn">Stale</Chip>}
    </span>
  );
}

/**
 * Every repository in the workspace, with the filter, search and sort that
 * slice it. All three work on the rows already in hand, so the table answers
 * without a round-trip.
 *
 * The filter lives in the query (?filter=stale), so a folded needs-attention
 * row can open the table on it and a filtered view can be shared; arriving
 * with #repositories brings the table into view.
 *
 * settings is whether the workspace has settings pages for the viewer (its
 * tracked flag); without them a repo with no gate says so rather than
 * linking to a page that is not there.
 */
export function ReposTable({ repos, settings }: { repos: DashRepo[]; settings: boolean }) {
  const [params, setParams] = useSearchParams();
  const wanted = params.get("filter");
  const filter: RepoFilter = isFilter(wanted) ? wanted : "all";
  const [search, setSearch] = useState("");
  const [sort, setSort] = useState<RepoSort>("cov");

  const setFilter = (next: RepoFilter) => {
    const updated = new URLSearchParams(params);
    if (next === "all") updated.delete("filter");
    else updated.set("filter", next);
    setParams(updated, { replace: true, preventScrollReset: true });
  };

  const location = useLocation();
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => {
    // jsdom has no scrollIntoView.
    if (location.hash === "#repositories") root.current?.scrollIntoView?.({ block: "start" });
  }, [location.key, location.hash]);

  const counts = repoCounts(repos);
  const rows = visibleRepos(repos, { filter, search, sort });

  return (
    <div className="ReposTable" id="repositories" ref={root}>
      <Toolbar
        label="Repository filters"
        left={
          <>
            <SegmentedControl
              label="Filter repositories"
              value={filter}
              onChange={(v) => setFilter(v as RepoFilter)}
              options={filterLabels.map(({ value, label }) => ({ value, label, count: counts[value] }))}
            />
            <span className="ReposTable__search">
              <TextInput
                type="search"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder="Search repositories…"
                aria-label="Search repositories"
              />
            </span>
          </>
        }
        right={
          <span className="ReposTable__sort">
            <Select aria-label="Sort by" value={sort} onChange={(e) => isSort(e.target.value) && setSort(e.target.value)}>
              {sortLabels.map(({ value, label }) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </Select>
          </span>
        }
      />
      <Card>
        <Card.Body flush>
          {rows.length === 0 ? (
            <EmptyState message="No repositories match." />
          ) : (
            <table>
              <thead>
                <tr>
                  <th>Repository</th>
                  <th>Coverage</th>
                  <th className="num">Δ</th>
                  {/* The last dozen uploads on the default branch, however long they took. */}
                  <th className="hide-sm">Trend</th>
                  <th>Gate</th>
                  <th className="hide-sm">Last upload</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((repo) => (
                  <tr key={`${repo.forge}/${repo.slug}`}>
                    <td>
                      <Link className="ReposTable__repo" to={routes.repo(repo.forge, repo.slug)}>
                        <Mono>{repo.name}</Mono>
                      </Link>
                    </td>
                    <td>{repo.coverage === null ? <span className="muted">—</span> : <CoverageBar value={repo.coverage} />}</td>
                    <td className="num">
                      <Delta value={repo.delta} />
                    </td>
                    <td className="hide-sm">
                      <Sparkline series={repo.series} stale={repo.stale} />
                    </td>
                    <td>
                      <GateCell repo={repo} settings={settings} />
                    </td>
                    <td className="hide-sm muted small">{repo.uploaded_at === null ? "never" : timeAgo(repo.uploaded_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </Card.Body>
      </Card>
    </div>
  );
}
