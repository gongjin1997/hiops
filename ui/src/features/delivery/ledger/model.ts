import type { Me, Navigation } from "@/lib/auth";
import type { AcceptanceReport, LedgerEntry } from "../api";
import M from "./messages.json";

const platformRead = "system.environment:read";
const projectRead = "delivery.project:read";

export function access(env: string, me?: Me, nav?: Navigation) {
  if (!me?.user?.id || !env || nav?.environmentId !== env || !nav.permissions?.includes(projectRead)) return;
  const platform = Array.isArray(nav.platformPermissions) && nav.platformPermissions.includes(platformRead) &&
    Array.isArray(me.platformPermissions) && me.platformPermissions.includes(platformRead);
  return {
    env, platform,
    key: JSON.stringify([env, me.user.subjectType, me.user.id, platform, [...nav.permissions].sort()]),
  };
}
export type Access = NonNullable<ReturnType<typeof access>>;
export type Filters = { all: boolean; q: string; scenario: string };
export type Page = { items: LedgerEntry[]; nextCursor?: string };

const identifier = (v: unknown) => typeof v === "string" && !!v && v === v.trim() &&
  v !== "." && v !== ".." && !/[\\/?#\p{Cc}]/u.test(v);

export function checkedPage(page: Page, env: string, all: boolean, cursors: string[]) {
  const seen = new Set<string>();
  if (!Array.isArray(page?.items) || page.items.length > 200) throw new Error(M.failed);
  for (const row of page.items) {
    if (!row || ![row.envId, row.projectId, row.id].every(identifier) || (!all && row.envId !== env) ||
      ![row.product, row.projectName, row.version, row.scenario].every(v => typeof v === "string") ||
      seen.has(row.id)) throw new Error(M.failed);
    seen.add(row.id);
  }
  const next = page.nextCursor;
  if (next !== undefined && (typeof next !== "string" || !next.trim() || !page.items.length || cursors.includes(next))) {
    throw new Error(M.invalidCursor);
  }
  return page;
}

export function checkedReport(row: LedgerEntry, report: AcceptanceReport) {
  if (
    report?.id !== row.id ||
    report.envId !== row.envId ||
    report.projectId !== row.projectId ||
    (row.reportDigest && report.reportDigest !== row.reportDigest) ||
    (row.planDigest && report.planDigest !== row.planDigest)
  ) {
    throw new Error(M.reportFailed);
  }
  return report;
}
