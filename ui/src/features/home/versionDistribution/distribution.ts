import type { VersionDistributionItem } from "@/api/schema";
import type { Navigation } from "@/lib/auth";
import type { Environment } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import type { EnvBusinessMetrics } from "../api";
import L from "./messages.json";

export type Row = VersionDistributionItem & { envId: string; environment: string };
export type Report = Partial<EnvBusinessMetrics> & { envId?: string; versionDistribution?: VersionDistributionItem[] | null };

export function permitsMetrics(nav: Navigation | undefined, env: string) {
  return nav?.environmentId === env && Array.isArray(nav.permissions) && nav.permissions.includes("observe.metric:read");
}

const name = (s: unknown) => typeof s === "string" && s.trim() ? s : undefined;
export const count = (v: unknown) => typeof v === "number" && Number.isSafeInteger(v) && v >= 0 ? formatNumber(v) : L.unknown;

// 环境接口必须与当前地址一致。平台汇总只展示已授权目录中的环境，不逐个发请求。
export function distribution(report: Report | undefined, envs: Environment[], env?: string) {
  if (!Array.isArray(report?.versionDistribution) || (env ? report.envId !== env : !!report.envId)) return;
  const names = new Map(envs.map(e => [e.id, e.name]));
  const rows: Row[] = [];
  let hidden = false;
  for (const r of report.versionDistribution) {
    const id = name(r?.envId);
    if (!id || !names.has(id) || (env && id !== env)) {
      hidden = true;
      continue;
    }
    rows.push({
      envId: id, environment: name(names.get(id)) ?? id,
      product: name(r.product), serviceName: name(r.serviceName), version: name(r.version), targetKind: name(r.targetKind),
      instanceCount: r.instanceCount, totalReplicas: r.totalReplicas,
    });
  }
  return { rows, hidden };
}
