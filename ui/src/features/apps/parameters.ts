import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import { errorText } from "@/lib/query/action";
import type { TemplateParam } from "./api";
import P from "./parameterMessages.json";

export const paramKind = (p: TemplateParam) =>
  p.type === "boolean" ? "bool" : p.type === "hosts" ? "host" : p.type || "string";

export const booleanValue = (raw: unknown) => {
  if (raw == null) return undefined;
  if (typeof raw === "boolean") return String(raw);
  if (typeof raw !== "string") return null;
  const value = raw.trim();
  if (!value) return undefined;
  return value === "true" || value === "false" ? value : null;
};

export function withDefault(p: TemplateParam, value?: string): TemplateParam {
  const next = { ...p };
  if (value === undefined || value === "") delete next.defaultValue;
  else next.defaultValue = value;
  return next;
}

export function parameterError(err: unknown) {
  if (!err) return undefined;
  if (isApiError(err) && err.fieldErrors.length) {
    return err.fieldErrors.map(f => f.field + msg.common.titleSep + f.message).join(msg.common.listSep);
  }
  return errorText(err);
}

export type Override = { type: string; value: string };
export function stackValues(defs: TemplateParam[], overrides: ReadonlyMap<string, Override>) {
  // 只提交手动填写的参数。默认值由当前模板解析，不能把缺省的布尔值补成 false。
  const inputs = new Map<string, string>();
  const rows = defs.map(param => {
    const type = paramKind(param);
    const entry = overrides.get(param.key);
    const override = entry?.type === type ? entry.value : undefined;
    if (override !== undefined && override !== "") inputs.set(param.key, override);
    const value = override ?? param.defaultValue;
    const resolved = value === "" ? param.defaultValue : value;
    const invalid = type === "bool" && booleanValue(resolved) === null;
    const missing = type === "bool" ? booleanValue(resolved) === undefined : !resolved;
    return { param, value, resolved, override, missing, invalid };
  });
  return { rows, inputs: Object.fromEntries(inputs) };
}

// 预览按原始行号报错，等号后的文本原样保存，批量修改不更改已有参数的顺序及元数据。
export function previewParameters(text: string, params: TemplateParam[]) {
  const next = [...params];
  const found = new Map<string, number>();
  const duplicates = new Set<string>();
  params.forEach((p, i) => {
    const key = p.key.trim();
    if (found.has(key)) duplicates.add(key);
    found.set(key, i);
  });
  const seen = new Set<string>();
  const lines: { line: number; key: string; issue?: string; replace: boolean }[] = [];
  for (const [index, raw] of text.split(/\r?\n/).entries()) {
    if (!raw.trim() || raw.trimStart().startsWith("#")) continue;
    const eq = raw.indexOf("=");
    const key = eq < 0 ? "" : raw.slice(0, eq).trim();
    const pos = found.get(key);
    const p = pos === undefined ? { key, type: "string" } : params[pos];
    const kind = paramKind(p);
    const value = raw.slice(eq + 1);
    const normalized = kind === "bool" ? booleanValue(value) : value;
    let issue: string | undefined;
    if (!key || /\s/.test(key)) issue = P.bulkInvalid;
    else if (seen.has(key) || duplicates.has(key)) issue = P.bulkDuplicate;
    else if (kind === "host") issue = P.bulkHost;
    else if (!["string", "bool"].includes(kind)) issue = P.bulkType;
    else if (normalized === null) issue = P.boolInvalid;
    lines.push({ line: index + 1, key, issue, replace: pos !== undefined });
    seen.add(key);
    if (!issue) next[pos ?? next.length] = withDefault(p, normalized ?? undefined);
  }
  return { lines, next };
}
