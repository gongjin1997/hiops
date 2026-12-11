// 审批中心（P6-14，DESIGN.md 7.11 / 19-approvals.png + P5-13 计划摘要与内容不可变展示、SoD 职责分离）。
import React, { useMemo, useState } from "react";
import {
  Alert,
  Button,
  CodeViewer,
  CopyText,
  DataTable,
  Descriptions,
  Drawer,
  FormField,
  Modal,
  PageCard,
  SearchInput,
  StatusDot,
  Tabs,
  Tag,
  TextArea,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

const TYPE_LABELS = {
  operation_risk: "高危操作",
  change: "变更计划",
  checkpoint: "编排检查点",
  resource_request: "资源申请",
};

export default function ApprovalsPage() {
  const { activeEnvId, user, hasPermission } = useAuth();
  const toast = useToast();
  const [scope, setScope] = useState("mine"); // mine | submitted | all
  const [keyword, setKeyword] = useState("");
  const [selected, setSelected] = useState(null);
  const [decision, setDecision] = useState(null); // { item, action: approve|reject|revoke }
  const [comment, setComment] = useState("");
  const [busy, setBusy] = useState(false);

  const summaryQ = useQuery(
    ["approvals-summary", activeEnvId],
    () => api.get(envPath(activeEnvId, "/approvals/summary")),
    { enabled: Boolean(activeEnvId) },
  );
  const listQ = useQuery(
    ["approvals-list", activeEnvId, scope],
    () => api.get(envPath(activeEnvId, "/approvals"), { query: { scope } }),
    { enabled: Boolean(activeEnvId), pollMs: 15000 },
  );
  const notifQ = useQuery(
    ["approvals-notifs", activeEnvId],
    () => api.get(envPath(activeEnvId, "/approvals/notifications")),
    { enabled: Boolean(activeEnvId) && scope === "notifications" },
  );

  const items = useMemo(() => {
    const raw = normalizeList(listQ.data);
    const q = keyword.trim().toLowerCase();
    if (!q) return raw;
    return raw.filter((item) =>
      `${item.title || ""} ${item.summary || ""} ${item.requester || ""} ${item.id || ""} ${item.planRef || ""}`.toLowerCase().includes(q),
    );
  }, [listQ.data, keyword]);

  async function submitDecision() {
    if (!decision) return;
    if (!comment.trim()) {
      toast.warning("请填写审批意见");
      return;
    }
    setBusy(true);
    try {
      await api.post(
        envPath(activeEnvId, `/approvals/${encodeURIComponent(decision.item.type)}/${encodeURIComponent(decision.item.id)}/decision`),
        { decision: decision.action, comment: comment.trim(), reason: comment.trim() },
      );
      toast.success(decision.action === "approve" ? "已批准" : decision.action === "revoke" ? "已撤销" : "已驳回");
      setDecision(null);
      setComment("");
      setSelected(null);
      listQ.refetch();
      summaryQ.refetch();
    } catch (err) {
      toast.error(err.message);
      listQ.refetch();
    } finally {
      setBusy(false);
    }
  }

  const canDecidePerm = hasPermission("approval.request:decide");

  return (
    <PageCard>
      <Tabs
        activeKey={scope}
        onChange={setScope}
        items={[
          { key: "mine", label: "待我处理", count: summaryQ.data?.pendingMine ?? summaryQ.data?.pending ?? 0 },
          { key: "submitted", label: "我提交的" },
          ...(canDecidePerm ? [{ key: "all", label: "全部" }] : []),
          { key: "notifications", label: "站内待办" },
        ]}
      />

      {scope === "notifications" ? (
        <DataTable
          loading={notifQ.loading}
          error={notifQ.error}
          onRetry={notifQ.refetch}
          rows={normalizeList(notifQ.data)}
          emptyTitle="暂无站内待办通知"
          columns={[
            { key: "title", title: "通知", render: (r) => <span className="name">{r.title || r.message}</span> },
            { key: "status", title: "状态", render: (r) => <StatusDot status={r.readAt ? "done" : "pending"} label={r.readAt ? "已读" : "未读"} /> },
            { key: "createdAt", title: "时间", num: true, render: (r) => formatTime(r.createdAt) },
            {
              key: "actions",
              title: "操作",
              render: (r) => !r.readAt ? (
                <Button
                  variant="link"
                  onClick={async () => {
                    await api.post(envPath(activeEnvId, `/approvals/notifications/${encodeURIComponent(r.id)}/read`), {});
                    notifQ.refetch();
                  }}
                >
                  标记已读
                </Button>
              ) : "—",
            },
          ]}
        />
      ) : (
        <>
          <Toolbar
            updatedAt={listQ.updatedAt}
            onRefresh={() => { listQ.refetch(); summaryQ.refetch(); }}
            refreshing={listQ.refreshing}
            hasFilter={Boolean(keyword)}
            onReset={() => setKeyword("")}
            left={<SearchInput value={keyword} onChange={setKeyword} placeholder="搜索事项、单号、申请人或计划" width={280} />}
          />
          <DataTable
            loading={listQ.loading}
            refreshing={listQ.refreshing}
            error={listQ.error}
            onRetry={listQ.refetch}
            rows={items}
            emptyTitle="暂无审批事项"
            columns={[
              { key: "type", title: "类型", render: (r) => <Tag>{TYPE_LABELS[r.type] || r.type}</Tag> },
              {
                key: "title",
                title: "事项与计划摘要",
                render: (r) => (
                  <div>
                    <button type="button" className="btn link" onClick={() => setSelected(r)}>
                      {r.title || r.summary || r.id}
                    </button>
                    {r.planDigest ? (
                      <div className="hint mono">
                        计划摘要：{r.planDigest.slice(0, 16)}…{r.planImmutable ? "（已冻结）" : ""}
                      </div>
                    ) : null}
                  </div>
                ),
              },
              { key: "requester", title: "申请人", render: (r) => r.requester || r.createdBy || "—" },
              { key: "reason", title: "申请理由", render: (r) => r.reason || "—" },
              { key: "createdAt", title: "提交时间", num: true, render: (r) => formatTime(r.createdAt) },
              { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
              {
                key: "actions",
                title: "操作",
                render: (r) => {
                  const isSelf = r.requester === user?.username || r.createdBy === user?.username;
                  const pending = r.status === "pending" || r.status === "awaiting_approval" || r.status === "pending_approval";
                  return (
                    <div className="actions">
                      <Button variant="link" onClick={() => setSelected(r)}>详情</Button>
                      {pending && canDecidePerm && !isSelf ? (
                        <>
                          <Button variant="link" onClick={() => setDecision({ item: r, action: "approve" })}>批准</Button>
                          <Button variant="link" className="danger-text" onClick={() => setDecision({ item: r, action: "reject" })}>驳回</Button>
                        </>
                      ) : pending && isSelf ? (
                        <span className="hint">需由另一人审批</span>
                      ) : null}
                      {r.type === "operation_risk" && r.status === "approved" && canDecidePerm ? (
                        <Button variant="link" className="danger-text" onClick={() => setDecision({ item: r, action: "revoke" })}>撤销</Button>
                      ) : null}
                    </div>
                  );
                },
              },
            ]}
          />
        </>
      )}

      <Drawer
        open={Boolean(selected)}
        title={`审批详情 · ${selected?.title || selected?.id || ""}`}
        onClose={() => setSelected(null)}
        footer={selected ? (
          <>
            <Button onClick={() => setSelected(null)}>关闭</Button>
            {(selected.status === "pending" || selected.status === "awaiting_approval") && canDecidePerm && selected.requester !== user?.username ? (
              <>
                <Button variant="danger-outline" onClick={() => setDecision({ item: selected, action: "reject" })}>驳回</Button>
                <Button variant="primary" onClick={() => setDecision({ item: selected, action: "approve" })}>批准</Button>
              </>
            ) : null}
          </>
        ) : null}
      >
        {selected ? (
          <div className="col" style={{ gap: 20 }}>
            {selected.requester === user?.username ? (
              <Alert tone="info">职责分离约束：申请人不可决定自己的审批事项，需由另一位具有审批权限的成员处理。</Alert>
            ) : null}
            <Descriptions
              cols={2}
              items={[
                { label: "单号", value: <CopyText text={selected.id} /> },
                { label: "审批类型", value: TYPE_LABELS[selected.type] || selected.type },
                { label: "状态", value: <StatusDot status={selected.status} /> },
                { label: "申请人", value: selected.requester || selected.createdBy },
                { label: "关联计划", value: selected.planKind ? `${selected.planKind} · ${selected.planRef || ""}` : "—" },
                { label: "计划 SHA-256 摘要", value: selected.planDigest ? <CopyText text={selected.planDigest} truncate /> : "—" },
                { label: "已批准摘要", value: selected.approvedDigest ? <CopyText text={selected.approvedDigest} truncate /> : "—" },
                { label: "冻结状态", value: selected.planImmutable ? "批准后不可修改" : "未冻结" },
              ]}
            />
            {selected.planSummary ? (
              <div>
                <h3 className="form-section" style={{ marginTop: 0 }}>审批计划内容明细</h3>
                <CodeViewer language="json" code={JSON.stringify(selected.planSummary, null, 2)} />
              </div>
            ) : null}
          </div>
        ) : null}
      </Drawer>

      <Modal
        open={Boolean(decision)}
        title={decision?.action === "approve" ? "批准申请" : decision?.action === "revoke" ? "撤销已批准审批单" : "驳回申请"}
        busy={busy}
        onClose={() => setDecision(null)}
        footer={(
          <>
            <Button onClick={() => setDecision(null)} disabled={busy}>取消</Button>
            <Button
              variant={decision?.action === "approve" ? "primary" : "danger"}
              loading={busy}
              onClick={submitDecision}
            >
              确认{decision?.action === "approve" ? "批准" : decision?.action === "revoke" ? "撤销" : "驳回"}
            </Button>
          </>
        )}
      >
        {decision ? (
          <div className="col" style={{ gap: 16 }}>
            <Descriptions
              cols={2}
              items={[
                { label: "事项", value: decision.item.title || decision.item.summary || decision.item.id },
                { label: "申请人", value: decision.item.requester || decision.item.createdBy },
                ...(decision.item.planDigest ? [{ label: "计划摘要", value: decision.item.planDigest, mono: true }] : []),
              ]}
            />
            <FormField label="审批意见" required help="必填，500 字以内，写入不可变审计日志。">
              <TextArea
                maxLength={500}
                value={comment}
                placeholder="请填写审批依据或驳回原因"
                onChange={(e) => setComment(e.target.value)}
              />
            </FormField>
          </div>
        ) : null}
      </Modal>
    </PageCard>
  );
}
