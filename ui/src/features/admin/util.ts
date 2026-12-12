// 系统管理分组纯辅助函数：级别映射、强临时密码生成、文件大小格式化与文本行解析。
import type { Tone } from "@/lib/status";

/** 将后端环境角色/级别（admin/manage、operator/operate、viewer/read）归入三档环境级别（DESIGN.md 8.7）。 */
export type EnvLevelRole = "admin" | "operator" | "viewer";
export type EnvLevelCode = "manage" | "operate" | "read";

export function normalizeEnvRole(role?: string, level?: string): EnvLevelRole {
  const v = (level || role || "").trim().toLowerCase();
  if (v === "admin" || v === "manage") return "admin";
  if (v === "operator" || v === "operate") return "operator";
  return "viewer";
}

export function envRoleToLevel(role: EnvLevelRole): EnvLevelCode {
  if (role === "admin") return "manage";
  if (role === "operator") return "operate";
  return "read";
}

/** 集成健康状态 -> 视觉色板。 */
export function integrationTone(status?: string): Tone {
  switch (status) {
    case "configured_tested":
      return "success";
    case "configured_untested":
      return "warning";
    case "test_failed":
      return "error";
    default:
      return "neutral";
  }
}

/** 访问令牌状态计算：已吊销 > 已过期 > 7 天内即将到期 > 有效。 */
export type TokenHealth = "revoked" | "expired" | "expiring" | "active";

export function computeTokenHealth(expiresAt: string, revokedAt?: string | null, nowMs = Date.now()): TokenHealth {
  if (revokedAt) return "revoked";
  const exp = Date.parse(expiresAt);
  if (Number.isNaN(exp) || exp <= nowMs) return "expired";
  if (exp - nowMs <= 7 * 24 * 3600 * 1000) return "expiring";
  return "active";
}

export function tokenHealthTone(health: TokenHealth): Tone {
  switch (health) {
    case "active":
      return "success";
    case "expiring":
      return "warning";
    case "expired":
      return "error";
    default:
      return "neutral";
  }
}

/** 生成符合密码策略（>=12 位且含大写、小写、数字、符号四类字符）的随机临时密码。 */
export function generateTempPassword(length = 16): string {
  const upper = "ABCDEFGHJKLMNPQRSTUVWXYZ";
  const lower = "abcdefghijkmnopqrstuvwxyz";
  const digits = "23456789";
  const symbols = "!@#$%^&*-_=+";
  const all = upper + lower + digits + symbols;
  const pick = (charset: string) => {
    const buf = new Uint32Array(1);
    if (typeof crypto !== "undefined" && crypto.getRandomValues) {
      crypto.getRandomValues(buf);
      return charset[buf[0] % charset.length];
    }
    return charset[Math.floor(Math.random() * charset.length)];
  };
  const chars = [pick(upper), pick(lower), pick(digits), pick(symbols)];
  while (chars.length < Math.max(12, length)) {
    chars.push(pick(all));
  }
  for (let i = chars.length - 1; i > 0; i -= 1) {
    const buf = new Uint32Array(1);
    const j = typeof crypto !== "undefined" && crypto.getRandomValues
      ? (crypto.getRandomValues(buf), buf[0] % (i + 1))
      : Math.floor(Math.random() * (i + 1));
    const tmp = chars[i];
    chars[i] = chars[j];
    chars[j] = tmp;
  }
  return chars.join("");
}

/** 把多行/逗号分隔文本拆成去重非空词条列表。 */
export function parseLineList(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(/[\r\n,]+/)) {
    const trimmed = part.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

/** 格式化字节大小。 */
export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GiB`;
}

/** 常用 IANA 维护时区选项（DESIGN.md 7.10）。 */
export const TIMEZONE_OPTIONS = [
  "Asia/Shanghai",
  "Asia/Hong_Kong",
  "Asia/Tokyo",
  "Asia/Singapore",
  "UTC",
  "Europe/London",
  "Europe/Berlin",
  "America/New_York",
  "America/Los_Angeles",
];
