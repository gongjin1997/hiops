import { validRunId } from "@/lib/executions/links";
import { apiUrl } from "@/lib/request/client";
import { collectionPath, type KernelRun, type KernelRunTarget } from "./api";

// The persisted browser receipt has the same shape for both agent protocols.
export const legacyCollectionLimit = 8 * 1024 * 1024;
export const collectionLimit = 1024 * 1024 * 1024;
const root = "/opt/hiops/files/";
const bytes = new TextEncoder();

export function validCollectionPath(path: string) {
  return path.startsWith(root) && bytes.encode(path).length <= 1024 &&
    !/[\p{Cc}\p{Cs}\\%:*?[\]]/u.test(path) &&
    path.slice(root.length).split("/").every(part => !!part && part.trim() === part && !part.startsWith("."));
}

export function validCollectionUser(id: string) {
  return id !== "root" && /^[A-Za-z_][A-Za-z0-9_.-]{0,63}$/.test(id);
}

export function validHosts(hosts: string[]) {
  return hosts.length > 0 && hosts.length <= 200 && new Set(hosts).size === hosts.length &&
    hosts.every(h => typeof h === "string" && h !== "" && h.trim() === h && bytes.encode(h).length <= 128 && !/[\0\r\n]/.test(h));
}

export interface FileReceipt {
  size: number;
  sha256: string;
  expiresAt: string;
}

const validId = (id: string) => typeof id === "string" && validRunId(id);

function validExpiry(value: string) {
  if (!/^\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.test(value)) return false;
  // 单独核对原始日历日期，避免时区换日或 Date.parse 将越界日期顺延至下月。
  const day = new Date(value.slice(0, 10)).getUTCDate();
  return Number.isFinite(Date.parse(value)) && day === Number(value.slice(8, 10));
}

// 仅比较回执地址，实际请求始终由本地路径拼装。
function receipt(env: string, run: string, target: KernelRunTarget): FileReceipt | undefined {
  const file = target.output;
  if (target.status !== "succeeded" || !file || typeof file !== "object") return;
  if (!("size" in file) || typeof file.size !== "number" || !Number.isSafeInteger(file.size) || file.size <= 0 || file.size > collectionLimit) return;
  if (!("sha256" in file) || typeof file.sha256 !== "string" || !/^[a-f0-9]{64}$/.test(file.sha256)) return;
  if (!("expiresAt" in file) || typeof file.expiresAt !== "string" || !validExpiry(file.expiresAt)) return;
  if (!("download" in file) || file.download !== apiUrl(collectionPath(env, run, target.id))) return;
  return { size: file.size, sha256: file.sha256, expiresAt: file.expiresAt };
}

export function isCollection(run: KernelRun) {
  return run.kind === "ops_job" && run.steps?.some(s => s.stepKey === "file-collect" || s.executorType === "opsFileCollect");
}

export function collectionRows(env: string, id: string, run: KernelRun) {
  if (!env || env === "." || env === ".." || run.envId !== env || run.id !== id || !validId(id) || run.kind !== "ops_job" || run.steps?.length !== 1) return [];
  const step = run.steps[0];
  const hosts = step.input?.hosts;
  const targets = step.targets;
  if (step.runId !== id || !validId(step.id) || step.stepKey !== "file-collect" || step.executorType !== "opsFileCollect" ||
    !Array.isArray(hosts) || !validHosts(hosts) || !Array.isArray(targets) || targets.length !== hosts.length) return [];

  const remaining = new Set(hosts);
  const ids = new Set<string>();
  for (const t of targets) {
    if (!t || !validId(t.id) || ids.has(t.id) || t.runId !== id || t.stepId !== step.id ||
      t.targetKind !== "host" || !remaining.delete(t.targetKey)) return [];
    ids.add(t.id);
  }
  return targets.map(target => ({ target, file: receipt(env, id, target) }));
}
