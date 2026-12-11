// 系统管理分组的接口（只调用 /api/v1；类型对照 Go 处理函数手写，OpenAPI 里没有结构）。
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, type Query } from "@/lib/request/client";
import { rangeToQuery } from "@/components/Toolbar/TimeRange";

/** 统一审计记录（internal/audit UnifiedAuditEntry）。操作日志与环境审计共用。 */
export interface AuditEntry {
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

export interface AuditPage {
  items: AuditEntry[];
  hasMore: boolean;
  total: number;
  totalCapped?: boolean;
}

export const adminKeys = {
  opLogs: (q: Query) => ["platform", "audit-logs", q] as const,
};

/**
 * GET /api/v1/system/audit-logs：游标翻页（before = 上一页最后一条的 id）。
 * 时间范围在查询键里只放档位（range、from、to 原样），起止时间在发请求时才换算——
 * 否则“近 7 天”的起点每次渲染都在变，查询键随之变化，会形成请求死循环。
 */
export function useOperationLogs(query: Query & { range?: string; from?: string; to?: string }) {
  return useQuery({
    queryKey: adminKeys.opLogs(query),
    queryFn: () => {
      const { range, from, to, ...rest } = query;
      return api.get<AuditPage>("/system/audit-logs", { query: { limit: 50, ...rest, ...rangeToQuery(range, from, to) } });
    },
    placeholderData: keepPreviousData,
  });
}
