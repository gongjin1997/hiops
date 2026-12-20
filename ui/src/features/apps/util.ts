// 应用部署纯辅助函数：堆栈名生成、批量参数解析、DAG 环检测、事件转日志行（零 UI 依赖）。
import type { LogLine } from "@/components/Log/LogViewer";
import type { ExecTarget } from "./api";

/** 生成默认堆栈名称 job-YYYYMMDD-HHmmss（不调用 toISOString，符合 R5）。 */
export function generateStackName(now: Date = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  const d = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}`;
  const t = `${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`;
  return `job-${d}-${t}`;
}

export interface ParsedParamRow {
  key: string;
  defaultValue: string;
}

/** 解析批量粘贴的 key=value 文本（忽略空行和 # 注释，按最后一次出现去重）。 */
export function parseBulkParams(text: string): ParsedParamRow[] {
  const map = new Map<string, string>();
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const eq = line.indexOf("=");
    if (eq <= 0) continue;
    const key = line.slice(0, eq).trim();
    const val = line.slice(eq + 1).trim();
    if (key) map.set(key, val);
  }
  return [...map.entries()].map(([key, defaultValue]) => ({ key, defaultValue }));
}

export function moveItem<T>(list: T[], from: number, to: number): T[] {
  if (from < 0 || to < 0 || from >= list.length || to >= list.length || from === to) return list;
  const copy = [...list];
  const [item] = copy.splice(from, 1);
  if (item === undefined) return list;
  copy.splice(to, 0, item);
  return copy;
}

/** 检测有向依赖图是否存在循环依赖（用于步骤编排器和运行组成员校验）。 */
export function hasDependencyCycle(nodes: { key: string; dependsOn?: string[] }[]): boolean {
  const map = new Map<string, string[]>();
  for (const n of nodes) map.set(n.key, n.dependsOn ?? []);
  const state = new Map<string, 0 | 1 | 2>();
  const dfs = (k: string): boolean => {
    state.set(k, 1);
    for (const dep of map.get(k) ?? []) {
      if (!map.has(dep)) continue;
      const st = state.get(dep) ?? 0;
      if (st === 1) return true;
      if (st === 0 && dfs(dep)) return true;
    }
    state.set(k, 2);
    return false;
  };
  for (const n of nodes) {
    if ((state.get(n.key) ?? 0) === 0 && dfs(n.key)) return true;
  }
  return false;
}

export interface RawRunEvent {
  seq: number;
  eventType: string;
  status: string;
  message?: string;
  createdAt?: string;
}

export function eventsToLogLines(events: RawRunEvent[]): LogLine[] {
  return events.map((ev) => {
    const level: LogLine["level"] =
      ev.status === "failed" || ev.eventType.includes("fail")
        ? "error"
        : ev.status === "succeeded_with_warnings" || ev.status === "unconfirmed" || ev.status === "manual_intervention"
          ? "warn"
          : ev.eventType.startsWith("run.")
            ? "system"
            : "info";
    const text = `[#${ev.seq}] [${ev.eventType}/${ev.status}] ${ev.message || ""}`.trim();
    return { text, level };
  });
}

export interface TargetReadback {
  sha256?: string;
  filePath?: string;
  httpStatus?: number;
  exitCode?: number;
}

const SHA256_RE = /^[0-9a-f]{64}$/i;

function intInRange(value: unknown, min: number, max: number): number | undefined {
  return typeof value === "number" && Number.isInteger(value) && value >= min && value <= max ? value : undefined;
}

// 与节点回执校验一致，取消、未确认和自相矛盾的回执均不推断退出码。
function scriptExitCode({ status, output }: Pick<ExecTarget, "status" | "output">) {
  if (!output || (output.canceled !== undefined && output.canceled !== false)) return;
  if (status === "succeeded" && output.success === true && output.exitCode === 0) return 0;
  if (status === "failed" && output.success === false) return intInRange(output.exitCode, 1, 255);
}

/** 仅从执行目标的 output / receipt 中按白名单提取可核验摘要、路径、HTTP 状态码与可信退出码，不展开任意原始正文。 */
export function readTargetReadback(
  target: Pick<ExecTarget, "status" | "output" | "receipt">,
  executorType?: string,
): TargetReadback {
  const out = target.output && typeof target.output === "object" ? target.output : undefined;
  const rec = target.receipt && typeof target.receipt === "object" ? target.receipt : undefined;
  const rawSha = typeof out?.sha256 === "string" ? out.sha256.trim() : "";
  const sha256 = SHA256_RE.test(rawSha) ? rawSha.toLowerCase() : undefined;
  const httpStatus = intInRange(rec?.httpStatus, 100, 599) ?? intInRange(out?.httpStatus, 100, 599);
  const exitCode = executorType === "script" ? scriptExitCode(target) : undefined;
  const rawPath = executorType === "sendFile" && typeof out?.message === "string" ? out.message.trim() : "";
  const filePath = rawPath.startsWith("/") && !/[\r\n]/.test(rawPath) ? rawPath : undefined;
  return { sha256, filePath, httpStatus, exitCode };
}

export function hasTargetReadback(rb: TargetReadback): boolean {
  return Boolean(rb.sha256 || rb.filePath || rb.httpStatus !== undefined || rb.exitCode !== undefined);
}
