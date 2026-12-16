import type { HexGroup } from "@/components/Hex/HexGrid";
import type { Tone } from "@/lib/status";
import { msg } from "@/i18n";
import { channelOf, type Target } from "./scope";
import L from "./messages.json";

export type ResponseCode = "ok" | "timeout" | "unregistered" | "rejected" | "denied" | "duplicateReg" | "registered" | "unchecked";
export type Outcome = ResponseCode | "pending" | "working" | "failed" | "missing";
export type FileResult = "match" | "mismatch" | "unchecked";
export type Row = Target & { outcome: Outcome; file?: FileResult; checkedAt?: string; reason?: string };
export const categories = ["ok", "timeouts", "registration", "different"] as const;
export type Category = typeof categories[number];

export function category(row: Row): Category | undefined {
  switch (row.outcome) {
    case "ok": return row.file === "mismatch" ? "different" :
      row.file === undefined || row.file === "match" ? "ok" : undefined;
    case "timeout": case "registered": return "timeouts";
    case "unregistered": case "rejected": case "denied": case "duplicateReg": return "registration";
  }
}

export function status(row: Row) {
  const key = row.outcome === "rejected" && !row.master ? "disabled" :
    row.outcome === "denied" && !row.master ? "forbidden" : row.outcome;
  return L.statusText[key];
}

export function tone(row: Row): Tone {
  switch (row.outcome) {
    case "ok": return "success";
    case "working": return "processing";
    case "unregistered": case "duplicateReg": return "warning";
    case "rejected": return row.master ? "error" : "neutral";
    case "timeout": case "denied": case "failed": return "error";
    default: return "neutral";
  }
}

export const fileLabel = (r: Row) => r.master ? L[r.file ?? "unchecked"] : msg.common.empty;
export const channelLabel = (r: Target) => r.master?.name ?? "Go Agent";

export function advice(row: Row) {
  if (row.reason || row.blocked) return row.reason || row.blocked!;
  if (row.outcome === "ok") {
    if (row.file === "mismatch") return L.advice.mismatch;
    if (row.file === "unchecked") return L.noFileResult;
    return msg.common.empty;
  }
  if (!row.master) {
    if (row.outcome === "rejected") return L.advice.disabled;
    if (row.outcome === "unregistered") return L.advice.agentMissing;
    if (row.outcome === "denied") return L.advice.forbidden;
  }
  return L.advice[row.outcome];
}

export function gridState(r: Row) {
  if (r.file === "mismatch") return "err";
  if (r.outcome === "failed" || r.outcome === "ok" && category(r) !== "ok") return "idle";
  const t = tone(r);
  return t === "success" ? "ok" : t === "warning" ? "warn" : t === "error" ? "err" : "idle";
}

export function groupHosts(rows: Row[]) {
  const groups = new Map<string, HexGroup>();
  const counts = { ok: 0, warn: 0, err: 0, idle: 0 };
  for (const r of rows) {
    const key = channelOf(r);
    const group: HexGroup = groups.get(key) ?? { key, name: channelLabel(r), items: [] };
    if (r.master && !r.blocked) group.name = channelLabel(r);
    const state = gridState(r);
    counts[state]++;
    group.items.push({ id: r.id, name: r.name, ip: r.address, state, why: [status(r), fileLabel(r), advice(r)].filter(x => x !== msg.common.empty).join(" · ") });
    groups.set(key, group);
  }
  return { groups: [...groups.values()], counts };
}

export function statistics(rows: Row[]) {
  const counts = { ok: 0, timeouts: 0, registration: 0, different: 0 };
  const reasons = new Map<string, number>();
  let agents = 0, files = 0;
  for (const row of rows) {
    const key = category(row);
    if (key) counts[key]++;
    if (key === "registration") reasons.set(status(row), (reasons.get(status(row)) ?? 0) + 1);
    if (key === "timeouts" && !row.master) agents++;
    if (row.file === "match" || row.file === "mismatch") files++;
  }
  return { counts, agents, files, reasons };
}
