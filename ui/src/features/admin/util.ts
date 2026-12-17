// 系统管理分组纯辅助函数：级别映射、账号状态、令牌健康度、文件大小格式化与文本行解析。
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

/** 判断账号状态要用的字段（AdminAccount 的子集）。 */
export interface AccountState {
  status: string;
  lockedUntil?: string;
  mustChangePassword?: boolean;
  tempPasswordExpiresAt?: string;
}

/** 显示用的账号状态（docs/design/页面设计.md 7.17）：锁定期内为“已锁定”，否则就是账号状态（正常、待设密码、已停用）。 */
export function accountDisplayStatus(a: AccountState, nowMs = Date.now()): string {
  return a.status !== "disabled" && !!a.lockedUntil && Date.parse(a.lockedUntil) > nowMs ? "locked" : a.status;
}

export function accountStatusTone(status: string): Tone {
  if (status === "active") return "success";
  if (status === "pending" || status === "locked") return "warning";
  return "neutral";
}

/** 状态后的标签：临时密码过期还没改 → 临时密码已过期；还没改掉临时密码或升级前待激活 → 须改密（已停用的不加）。 */
export type AccountPasswordTag = "tempExpired" | "mustChange" | null;

export function accountPasswordTag(a: AccountState, nowMs = Date.now()): AccountPasswordTag {
  if (a.mustChangePassword && a.tempPasswordExpiresAt && Date.parse(a.tempPasswordExpiresAt) <= nowMs) return "tempExpired";
  if ((a.mustChangePassword || a.status === "pending") && a.status !== "disabled") return "mustChange";
  return null;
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

/** 常用 IANA 维护时区选项（docs/design/页面设计.md 7.10）。 */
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
