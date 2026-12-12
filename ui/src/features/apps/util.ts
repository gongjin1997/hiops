// 应用部署纯辅助函数：状态色板、堆栈名生成、批量参数解析、DAG 环检测、结构化步骤字段定义、事件转日志行（零 UI 依赖）。
import type { LogLine } from "@/components/Log/LogViewer";
import type { Tone } from "@/lib/status";

export function runStatusTone(status: string): Tone {
  switch (status) {
    case "succeeded":
      return "success";
    case "running":
      return "processing";
    case "succeeded_with_warnings":
    case "unconfirmed":
    case "manual_intervention":
      return "warning";
    case "failed":
      return "error";
    default:
      return "neutral";
  }
}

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

export type StepFieldKind = "text" | "host" | "method" | "port" | "script";

export interface StepConfigFieldSpec {
  key: string;
  labelKey:
    | "scriptId"
    | "command"
    | "execUser"
    | "sourcePath"
    | "targetPath"
    | "hosts"
    | "url"
    | "method"
    | "sqlFile"
    | "sqlVersion"
    | "target"
    | "port"
    | "skipParam"
    | "note";
  kind: StepFieldKind;
}

/** 根据步骤执行器类型返回结构化属性字段（严禁 JSON 表单，DESIGN.md R1）。 */
export function stepConfigFields(stepType: string): StepConfigFieldSpec[] {
  const t = stepType.toLowerCase();
  if (t.includes("api") || t.includes("http")) {
    return [
      { key: "method", labelKey: "method", kind: "method" },
      { key: "url", labelKey: "url", kind: "text" },
      { key: "note", labelKey: "note", kind: "text" },
    ];
  }
  if (t.includes("sql") || t.includes("db")) {
    return [
      { key: "sqlFile", labelKey: "sqlFile", kind: "text" },
      { key: "sqlVersion", labelKey: "sqlVersion", kind: "text" },
      { key: "target", labelKey: "target", kind: "text" },
    ];
  }
  if (t.includes("file") || t.includes("upload") || t.includes("dispatch") || t.includes("artifact")) {
    return [
      { key: "sourcePath", labelKey: "sourcePath", kind: "text" },
      { key: "targetPath", labelKey: "targetPath", kind: "text" },
      { key: "hosts", labelKey: "hosts", kind: "host" },
      { key: "execUser", labelKey: "execUser", kind: "text" },
    ];
  }
  if (t.includes("wait") || t.includes("check")) {
    return [
      { key: "target", labelKey: "target", kind: "text" },
      { key: "port", labelKey: "port", kind: "port" },
      { key: "skipParam", labelKey: "skipParam", kind: "text" },
    ];
  }
  if (t.includes("script") || t.includes("shell") || t.includes("cmd") || t.includes("command")) {
    return [
      { key: "scriptId", labelKey: "scriptId", kind: "script" },
      { key: "hosts", labelKey: "hosts", kind: "host" },
      { key: "execUser", labelKey: "execUser", kind: "text" },
      { key: "note", labelKey: "note", kind: "text" },
    ];
  }
  return [
    { key: "command", labelKey: "command", kind: "text" },
    { key: "hosts", labelKey: "hosts", kind: "host" },
    { key: "execUser", labelKey: "execUser", kind: "text" },
    { key: "note", labelKey: "note", kind: "text" },
  ];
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
