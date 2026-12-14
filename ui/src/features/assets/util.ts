// 资产管理纯辅助函数：主机蜂窝状态判定、生命周期色板、CSV 导出、校验与字节格式化（零 UI 依赖）。
import type { Enrollment } from "./api";
import type { Tone } from "@/lib/status";

export function lifecycleTone(status: string): Tone {
  switch (status) {
    case "active":
      return "success";
    case "maintenance":
      return "warning";
    case "planned":
      return "processing";
    default:
      return "neutral";
  }
}

export function enrollmentTone(status: string): Tone {
  switch (status) {
    case "online":
      return "success";
    case "claimed":
      return "processing";
    case "issued":
      return "warning";
    default:
      return "neutral";
  }
}

export function agentTone(status: string): Tone {
  switch (status) {
    case "online":
      return "success";
    case "offline":
      return "error";
    case "registered":
      return "warning";
    default:
      return "neutral";
  }
}

/** 校验简单 IPv4 或 IPv6 地址。 */
export function isValidIpAddress(raw: string): boolean {
  const s = raw.trim();
  if (!s) return false;
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s);
  if (v4) return v4.slice(1).every((oct) => Number(oct) >= 0 && Number(oct) <= 255);
  return /^[0-9a-fA-F:]+$/.test(s) && s.includes(":");
}

/** 校验 64 位小写或大写十六进制 SHA-256 摘要。 */
export function isValidSha256(raw: string): boolean {
  return /^[0-9a-fA-F]{64}$/.test(raw.trim());
}

/** 校验资产模型编码（字母开头，仅字母/数字/下划线）。 */
export function isValidModelCode(raw: string): boolean {
  return /^[A-Za-z][A-Za-z0-9_]{1,63}$/.test(raw.trim());
}

/** 将字节数格式化为 GiB / MiB。 */
export function formatMemoryBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return "";
  const gib = bytes / (1024 * 1024 * 1024);
  if (gib >= 1) return `${gib.toFixed(gib >= 10 ? 0 : 1)} GiB`;
  return `${Math.round(bytes / (1024 * 1024))} MiB`;
}

/** 生成带 UTF-8 BOM 的 CSV 文本（自动转义逗号、引号、换行并防公式注入）。 */
export function buildCsv(headers: string[], rows: (string | number | undefined | null)[][]): string {
  const esc = (v: string | number | undefined | null) => {
    let s = v === null || v === undefined ? "" : String(v);
    if (/^[=+\-@\t\r]/.test(s)) s = `'${s}`;
    if (/[",\r\n]/.test(s)) s = `"${s.replaceAll('"', '""')}"`;
    return s;
  };
  const lines = [headers.map(esc).join(","), ...rows.map((r) => r.map(esc).join(","))];
  return `\uFEFF${lines.join("\r\n")}`;
}

export function downloadCsv(filename: string, headers: string[], rows: (string | number | undefined | null)[][]): void {
  const blob = new Blob([buildCsv(headers, rows)], { type: "text/csv;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  a.click();
  URL.revokeObjectURL(url);
}

/** 拆分多行非空列表。 */
export function splitLines(raw?: string): string[] {
  if (!raw) return [];
  return [...new Set(raw.split(/\r?\n/).map((x) => x.trim()).filter(Boolean))];
}

export const enrollmentFilename = "enroll-ticket.json";

/** 只发送 EnrollTicket 的九个字段。节点拒绝签发记录的 status 等额外字段。 */
export function buildEnrollTicket(origin: string, record: Enrollment): string | null {
  const { id, nodeId, name, address, environment, expiresAt, token } = record;
  if (record.status !== "issued" || !token || !/^[!-~]{32,512}$/.test(token) ||
      !id || !nodeId || !name || !environment || !address || !isValidIpAddress(address) ||
      !expiresAt || !Number.isFinite(Date.parse(expiresAt))) return null;
  try {
    const server = new URL(origin);
    if (!["https:", "http:"].includes(server.protocol) || server.origin !== origin) return null;
    return JSON.stringify({ version: 1, server: server.origin, id, nodeId, name, address, environment, expiresAt, token });
  } catch {
    return null;
  }
}

/** 命令行只使用固定文件名，不拼接票据、主机名或地址。 */
export function buildEnrollCommand(origin: string): string {
  const httpFlag = origin.startsWith("http://") ? " --allow-http" : "";
  const ticket = "./" + enrollmentFilename;
  return `chmod 600 ${ticket} &&\nchmod u+x ./hiops-agent &&\n./hiops-agent enroll --ticket-file ${ticket}${httpFlag} &&\nrm -f ${ticket}`;
}
