// 运维作业纯辅助函数：状态色板、绝对路径校验、文件权限模式解析、脚本语言映射（零 UI 依赖）。
import type { CodeLanguage } from "@/components/Code/Code";
import type { Tone } from "@/lib/status";

export function execStatusTone(status: string): Tone {
  switch (status) {
    case "succeeded":
      return "success";
    case "running":
    case "queued":
    case "pending":
      return "processing";
    case "paused":
    case "unconfirmed":
    case "succeeded_with_warnings":
      return "warning";
    case "failed":
    case "manual_intervention":
      return "error";
    default:
      return "neutral";
  }
}

export function scriptStatusTone(status: string): Tone {
  switch (status) {
    case "approved":
      return "success";
    case "pending_approval":
    case "unconfirmed":
      return "warning";
    case "revoked":
      return "error";
    default:
      return "neutral";
  }
}

/** 校验目标绝对路径（以 / 开头且不含 .. 路径穿越和空字符）。 */
export function isValidAbsolutePath(raw: string): boolean {
  const s = raw.trim();
  if (!s.startsWith("/") || s.length < 2) return false;
  if (s.includes("\0") || s.split("/").includes("..")) return false;
  return true;
}

/** 把八进制字符串（如 0644 / 755）转换为整数权限值。 */
export function parseOctalMode(raw: string, fallback = 0o644): number {
  const s = raw.trim();
  if (!/^[0-7]{3,4}$/.test(s)) return fallback;
  return Number.parseInt(s, 8);
}

/** 将后端脚本类型映射为 CodeEditor 语言标识（仅限 shell / python）。 */
export function scriptCodeLanguage(type?: string): CodeLanguage {
  const t = (type ?? "").toLowerCase();
  if (t.includes("py")) return "python";
  return "shell";
}
