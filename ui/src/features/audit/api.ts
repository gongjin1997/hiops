// 审计日志分组接口（只调用 /api/v1；对照 internal/audit/query_api.go ListEnvAuditLogs）。
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, type Query } from "@/lib/request/client";
import { envApi } from "@/lib/env";
import { rangeToQuery } from "@/components/Toolbar/TimeRange";

export interface EnvAuditEntry {
  id: number;
  projectId?: string;
  occurredAt: string;
  actorType: string;
  actorId: string;
  actorName: string;
  action: string;
  resourceType: string;
  resourceId: string;
  outcome: string;
  sourceIp: string;
  requestId: string;
  detail?: Record<string, unknown>;
  signature: string;
  signAlgorithm: string;
  signKeyId?: string;
  verified: boolean;
  verificationStatus: "verified" | "unsigned" | "invalid" | string;
}

export interface EnvAuditPage {
  items: EnvAuditEntry[];
  hasMore: boolean;
  total: number;
  totalCapped?: boolean;
}

export const auditKeys = {
  logs: (env: string, q: Query) => [env, "audit-logs", q] as const,
};

export function useEnvAuditLogs(env: string, query: Query & { range?: string; from?: string; to?: string }) {
  return useQuery({
    queryKey: auditKeys.logs(env, query),
    queryFn: () => {
      const { range, from, to, ...rest } = query;
      return api.get<EnvAuditPage>(envApi(env, "/audit-logs"), {
        query: { limit: 50, ...rest, ...rangeToQuery(range, from, to) },
      });
    },
    placeholderData: keepPreviousData,
  });
}
