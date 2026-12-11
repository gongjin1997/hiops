// 环境审计日志（P6-13，DESIGN.md 7.10：游标翻页、主体/对象/动作筛选、HMAC 验签状态、抽屉查看脱敏详情）。
import React, { useState } from "react";
import {
  Button,
  CodeViewer,
  DataTable,
  Descriptions,
  Drawer,
  PageCard,
  SearchInput,
  StatusDot,
  Tag,
  Toolbar,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function AuditPage() {
  const { activeEnvId } = useAuth();
  const [keyword, setKeyword] = useState("");
  const [cursor, setCursor] = useState("");
  const [history, setHistory] = useState([]);
  const [selected, setSelected] = useState(null);

  const q = useQuery(
    ["env-audit-logs", activeEnvId, keyword, cursor],
    () => api.get(envPath(activeEnvId, "/audit-logs"), { query: { q: keyword || undefined, before: cursor || undefined, limit: 50 } }),
    { enabled: Boolean(activeEnvId) },
  );

  const rows = normalizeList(q.data);
  const nextCursor = q.data?.next || q.data?.nextCursor || "";

  return (
    <PageCard>
      <Toolbar
        updatedAt={q.updatedAt}
        onRefresh={q.refetch}
        hasFilter={Boolean(keyword)}
        onReset={() => { setKeyword(""); setCursor(""); setHistory([]); }}
        left={<SearchInput value={keyword} onChange={(v) => { setKeyword(v); setCursor(""); setHistory([]); }} placeholder="搜索主体、动作、资源或来源 IP" width={280} />}
      />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={rows}
        emptyTitle="暂无环境审计日志"
        nextCursor={nextCursor}
        hasPrevCursor={history.length > 0}
        onNextCursor={(nc) => { setHistory((h) => [...h, cursor]); setCursor(nc); }}
        onPrevCursor={() => { setCursor(history[history.length - 1] || ""); setHistory((h) => h.slice(0, -1)); }}
        columns={[
          { key: "occurredAt", title: "时间", num: true, render: (r) => formatTime(r.occurredAt) },
          { key: "actorName", title: "主体", render: (r) => `${r.actorName || r.actorId || "—"} (${r.actorType || "user"})` },
          { key: "action", title: "动作", mono: true },
          { key: "resource", title: "对象", mono: true, render: (r) => `${r.resourceType || ""}/${r.resourceId || ""}` },
          { key: "outcome", title: "结果", render: (r) => <StatusDot status={r.outcome === "success" || r.outcome === "succeeded" ? "succeeded" : "failed"} label={r.outcome} /> },
          {
            key: "verify",
            title: "签名校验",
            render: (r) => (
              <Tag tone={r.verificationStatus === "verified" ? "success" : r.verificationStatus === "unsigned" ? "warning" : "neutral"}>
                {r.verificationStatus === "verified" ? "已验签" : r.verificationStatus === "unsigned" ? "未签名" : (r.verificationStatus || "—")}
              </Tag>
            ),
          },
          { key: "actions", title: "操作", render: (r) => <Button variant="link" onClick={() => setSelected(r)}>详情</Button> },
        ]}
      />
      <Drawer open={Boolean(selected)} title="审计记录详情" onClose={() => setSelected(null)}>
        {selected ? (
          <div className="col" style={{ gap: 16 }}>
            <Descriptions
              cols={2}
              items={[
                { label: "时间", value: formatTime(selected.occurredAt) },
                { label: "主体", value: `${selected.actorName || selected.actorId} (${selected.actorType})` },
                { label: "动作", value: selected.action, mono: true },
                { label: "来源地址", value: selected.sourceIp, mono: true },
                { label: "请求编号", value: selected.requestId, mono: true },
                { label: "验签状态", value: selected.verificationStatus || "—" },
              ]}
            />
            <CodeViewer language="json" code={JSON.stringify(selected.detail || selected, null, 2)} />
          </div>
        ) : null}
      </Drawer>
    </PageCard>
  );
}
