import { msg } from "@/i18n";
import type { FlowAction, FlowRunDetail } from "../api";
import L from "./messages.json";

export type Decision = Extract<FlowAction, { key: string }>;
export type Choice = Omit<Decision, "reason"> & { revision: number; since: number };

const encoder = new TextEncoder();
export const bytes = (value: string) => encoder.encode(value).length;

// 与 httpx.ChangeReason 一致。最短按去除空白后的 UTF-8 字节数，最长按原文。
export function reasonError(value: string) {
  if (value.includes("\0") || /\p{Cs}/u.test(value)) return L.bad;
  const content = value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
  if (!content) return msg.common.reasonRequired;
  if (bytes(content) < 3) return L.short;
  if (bytes(value) > 2400) return L.long;
}

export function validRun(data: FlowRunDetail | undefined, id: string): data is FlowRunDetail {
  if (!data || !id || data.run?.id !== id || !Array.isArray(data.steps) || !Array.isArray(data.events)) return false;
  const keys = new Set<string>();
  for (const row of data.steps) {
    if (!row?.key || typeof row.key !== "string" || keys.has(row.key) ||
        typeof row.kind !== "string" || typeof row.state !== "string") return false;
    keys.add(row.key);
  }
  return data.events.every(ev => typeof ev?.action === "string" && typeof ev.reason === "string" && typeof ev.step === "string");
}

export function waiting(data: FlowRunDetail, key: string) {
  if (data.run.state !== "running" || !/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(key) ||
      !Array.isArray(data.run.spec?.steps)) return false;
  const declared = data.run.spec.steps.filter(step => step?.key === key);
  const row = data.steps.find(item => item.key === key);
  return declared.length === 1 && declared[0].kind === "checkpoint" && row?.kind === "checkpoint" && row.state === "waiting";
}

export function lastEvent(data: FlowRunDetail, key: string) {
  return data.events.reduce((max, e) => e.step === key ? Math.max(max, e.seq) : max, 0);
}

export function currentChoice(data: FlowRunDetail, choice: Choice) {
  return data.run.revision === choice.revision && waiting(data, choice.key) && lastEvent(data, choice.key) === choice.since;
}

export function confirmed(data: FlowRunDetail, choice: Choice, reason: string) {
  const { key, action, revision, since } = choice;
  const row = data.steps.find(item => item.key === key);
  const state = action === "approve" ? "succeeded" : "failed";
  return data.run.revision === revision && row?.kind === "checkpoint" && row.state === state && row.reason === reason &&
    data.events.some(ev => ev.step === key && ev.action === action && ev.seq > since && ev.reason === reason);
}
