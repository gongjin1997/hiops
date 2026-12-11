// 接口调用记录（P6-12，DESIGN.md 7.10，游标翻页与脱敏详情）。
import React, { useState } from "react";
import { Button, CodeViewer, DataTable, Drawer, PageCard, StatusDot, Tag, Toolbar } from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function CallsPage() {
  const { activeEnvId } = useAuth();
  const [selected, setSelected] = useState(null);
  const q = useQuery(["gw-calls", activeEnvId], () => api.get(envPath(activeEnvId, "/gateway/calls")), { enabled: Boolean(activeEnvId) });

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无接口调用记录"
        columns={[
          { key: "createdAt", title: "时间", num: true, render: (r) => formatTime(r.createdAt) },
          { key: "ruleName", title: "接口", render: (r) => <span className="name">{r.ruleName || r.ruleId || "—"}</span> },
          { key: "callerApp", title: "调用方（平台认定）", mono: true, render: (r) => r.callerApp || r.caller || "—" },
          { key: "statusCode", title: "状态码", num: true, render: (r) => <Tag tone={Number(r.statusCode) >= 400 ? "error" : "success"}>{r.statusCode || "—"}</Tag> },
          { key: "durationMs", title: "耗时（ms）", num: true },
          { key: "outcome", title: "结果", render: (r) => <StatusDot status={Number(r.statusCode) >= 400 ? "failed" : "succeeded"} /> },
          { key: "actions", title: "操作", render: (r) => <Button variant="link" onClick={() => setSelected(r)}>详情</Button> },
        ]}
      />
      <Drawer open={Boolean(selected)} title="调用记录详情（敏感字段已脱敏）" onClose={() => setSelected(null)}>
        <CodeViewer language="json" code={JSON.stringify(selected || {}, null, 2)} />
      </Drawer>
    </PageCard>
  );
}
