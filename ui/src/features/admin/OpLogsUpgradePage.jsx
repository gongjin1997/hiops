// 平台操作日志与平台升级（含升级遗留处理，P6-15，DESIGN.md 7.10 + P5-02）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  CodeViewer,
  ConfirmDanger,
  DataTable,
  Descriptions,
  Drawer,
  PageCard,
  SearchInput,
  StatusDot,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api } from "../../lib/request/client";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export function OpLogsPage() {
  const [keyword, setKeyword] = useState("");
  const [cursor, setCursor] = useState("");
  const [history, setHistory] = useState([]);
  const [selected, setSelected] = useState(null);

  const q = useQuery(
    ["sys-audit-logs", keyword, cursor],
    () => api.get("/system/audit-logs", { query: { q: keyword || undefined, before: cursor || undefined, limit: 50 } }),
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
        left={<SearchInput value={keyword} onChange={(v) => { setKeyword(v); setCursor(""); setHistory([]); }} placeholder="搜索操作人、动作、资源或 IP" width={280} />}
      />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={rows}
        emptyTitle="暂无平台操作日志"
        nextCursor={nextCursor}
        hasPrevCursor={history.length > 0}
        onNextCursor={(nc) => { setHistory((h) => [...h, cursor]); setCursor(nc); }}
        onPrevCursor={() => { setCursor(history[history.length - 1] || ""); setHistory((h) => h.slice(0, -1)); }}
        columns={[
          { key: "occurredAt", title: "时间", num: true, render: (r) => formatTime(r.occurredAt) },
          { key: "actorName", title: "操作人", render: (r) => `${r.actorName || r.actorId || "—"} (${r.actorType || "user"})` },
          { key: "action", title: "动作", mono: true },
          { key: "resource", title: "对象", mono: true, render: (r) => `${r.resourceType || ""}/${r.resourceId || ""}` },
          { key: "outcome", title: "结果", render: (r) => <StatusDot status={r.outcome === "success" || r.outcome === "succeeded" ? "succeeded" : "failed"} label={r.outcome} /> },
          { key: "actions", title: "操作", render: (r) => <Button variant="link" onClick={() => setSelected(r)}>详情</Button> },
        ]}
      />
      <Drawer open={Boolean(selected)} title="平台操作日志详情" onClose={() => setSelected(null)}>
        <CodeViewer language="json" code={JSON.stringify(selected || {}, null, 2)} />
      </Drawer>
    </PageCard>
  );
}

export function UpgradePage() {
  const toast = useToast();
  const [confirmStart, setConfirmStart] = useState(false);

  const upgQ = useQuery(["sys-upgrades"], () => api.get("/system/upgrades"));
  const leftQ = useQuery(["sys-upgrade-leftovers"], () => api.get("/system/upgrade-leftovers"));

  const status = upgQ.data || {};
  const leftovers = normalizeList(leftQ.data).filter((l) => !l.resolvedAt);

  return (
    <PageCard>
      <Toolbar
        updatedAt={upgQ.updatedAt}
        onRefresh={() => { upgQ.refetch(); leftQ.refetch(); }}
        right={status.candidateAvailable ? (
          <Button variant="primary" onClick={() => setConfirmStart(true)}>开始升级至 {status.candidateVersion}</Button>
        ) : null}
      />
      <div className="scroll fill card-pad">
        <div className="col" style={{ gap: 20 }}>
          {leftovers.length > 0 ? (
            <div className="card stack">
              <div style={{ padding: "12px 16px" }}>
                <Alert tone="warning" title={`存在 ${leftovers.length} 条升级遗留待人工处理`}>
                  完成处理后点击“标记已解决”，相关记录将记入平台审计日志。
                </Alert>
              </div>
              <DataTable
                compact
                inset
                rows={leftovers}
                columns={[
                  { key: "category", title: "类别", render: (r) => <Tag tone="warning">{r.category}</Tag> },
                  { key: "itemKey", title: "事项标识", mono: true },
                  { key: "reason", title: "原因与处理建议" },
                  {
                    key: "actions",
                    title: "操作",
                    render: (r) => (
                      <Button variant="link" onClick={async () => {
                        try {
                          await api.post(`/system/upgrade-leftovers/${encodeURIComponent(r.id)}/resolve`, { note: "已在控制台确认处理完成" });
                          toast.success("已标记为已解决");
                          leftQ.refetch();
                        } catch (err) { toast.error(err.message); }
                      }}>标记已解决</Button>
                    ),
                  },
                ]}
              />
            </div>
          ) : null}

          <Descriptions
            items={[
              { label: "当前构建版本", value: status.currentBuild || "—", mono: true },
              { label: "当前数据库结构", value: status.schemaVersion ? `v${status.schemaVersion}` : "—", mono: true },
              { label: "当前摘要", value: status.currentDigest || "—", mono: true },
              { label: "候选升级包", value: status.candidateAvailable ? status.candidateVersion : "无可用候选包" },
            ]}
          />

          <div className="card stack">
            <DataTable
              compact
              inset
              loading={upgQ.loading}
              rows={normalizeList(status.history)}
              emptyTitle="暂无平台升级记录"
              columns={[
                { key: "id", title: "升级单号", mono: true },
                { key: "targetVersion", title: "目标版本", mono: true },
                { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
                { key: "createdAt", title: "发起时间", num: true, render: (r) => formatTime(r.createdAt) },
                {
                  key: "actions",
                  title: "操作",
                  render: (r) => r.status === "awaiting_confirm" ? (
                    <Button variant="link" onClick={async () => {
                      try {
                        await api.post(`/system/upgrades/${encodeURIComponent(r.id)}/actions/confirm`, {});
                        toast.success("已确认安装升级");
                        upgQ.refetch();
                      } catch (err) { toast.error(err.message); }
                    }}>确认安装</Button>
                  ) : "—",
                },
              ]}
            />
          </div>
        </div>
      </div>

      <ConfirmDanger
        open={confirmStart}
        title={`升级平台至 ${status.candidateVersion || ""}`}
        description="升级过程将创建升级记录并等待确认安装，请确认已完成数据库备份。"
        confirmText={status.candidateVersion || "upgrade"}
        confirmLabel="发起升级"
        onClose={() => setConfirmStart(false)}
        onConfirm={async () => {
          try {
            await api.post("/system/upgrades/actions/start", { targetVersion: status.candidateVersion }, { idempotent: true });
            toast.success("升级任务已创建");
            setConfirmStart(false);
            upgQ.refetch();
          } catch (err) { toast.error(err.message); }
        }}
      />
    </PageCard>
  );
}
