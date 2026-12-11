// 统一执行记录视图（P6-11，DESIGN.md 7.10 + P5-15 执行内核 11 态字典 + 待核对/需人工处理三项带审计动作）。
import React, { useState } from "react";
import {
  Button,
  CodeViewer,
  CopyText,
  DataTable,
  Descriptions,
  Drawer,
  FilterSelect,
  FormField,
  Input,
  PageCard,
  SearchInput,
  StatusDot,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function ExecutionsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [keyword, setKeyword] = useState("");
  const [kindFilter, setKindFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [selected, setSelected] = useState(null);
  const [reason, setReason] = useState("");

  const execQ = useQuery(
    ["executions", activeEnvId, kindFilter, statusFilter],
    () => api.get(envPath(activeEnvId, "/executions"), { query: { kind: kindFilter || undefined, status: statusFilter || undefined } }),
    { enabled: Boolean(activeEnvId), pollMs: 10000 },
  );

  const rows = normalizeList(execQ.data).filter((r) =>
    !keyword.trim() || `${r.id || ""} ${r.name || ""} ${r.serviceName || ""} ${r.actor || ""}`.toLowerCase().includes(keyword.trim().toLowerCase()),
  );

  async function manualAction(id, action) {
    try {
      await api.post(envPath(activeEnvId, `/executions/${encodeURIComponent(id)}/actions/${action}`), {
        reason: reason.trim() || "运维人员现场核验确认",
      });
      toast.success(`已执行核验动作：${action}`);
      setReason("");
      execQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar
        updatedAt={execQ.updatedAt}
        onRefresh={execQ.refetch}
        refreshing={execQ.refreshing}
        hasFilter={Boolean(keyword || kindFilter || statusFilter)}
        onReset={() => { setKeyword(""); setKindFilter(""); setStatusFilter(""); }}
        left={(
          <>
            <SearchInput value={keyword} onChange={setKeyword} placeholder="搜索执行编号、对象或发起人" />
            <FilterSelect
              label="执行类型"
              value={kindFilter}
              onChange={setKindFilter}
              options={[
                { value: "", label: "全部类型" },
                { value: "delivery_plan", label: "交付计划" },
                { value: "deploy_stack", label: "部署堆栈" },
                { value: "release", label: "软件发布" },
                { value: "ops_job", label: "运维作业" },
                { value: "workflow_run", label: "编排运行" },
              ]}
            />
            <FilterSelect
              label="状态筛选"
              value={statusFilter}
              onChange={setStatusFilter}
              options={[
                { value: "", label: "全部状态" },
                { value: "running", label: "执行中" },
                { value: "unconfirmed", label: "待核对" },
                { value: "manual_intervention", label: "需人工处理" },
                { value: "succeeded", label: "成功" },
                { value: "failed", label: "失败" },
              ]}
            />
          </>
        )}
      />
      <DataTable
        loading={execQ.loading}
        error={execQ.error}
        onRetry={execQ.refetch}
        rows={rows}
        emptyTitle="暂无执行记录"
        columns={[
          { key: "id", title: "执行编号", mono: true, render: (r) => <Button variant="link" onClick={() => setSelected(r)}>{r.id}</Button> },
          { key: "kind", title: "类型", render: (r) => <Tag>{r.kind || r.type}</Tag> },
          { key: "name", title: "对象 / 作业", render: (r) => <span className="name">{r.name || r.serviceName || r.sourceRef || "—"}</span> },
          { key: "status", title: "统一状态", render: (r) => <StatusDot status={r.status} /> },
          { key: "actor", title: "发起人" },
          { key: "createdAt", title: "开始时间", num: true, render: (r) => formatTime(r.createdAt || r.startedAt) },
          { key: "actions", title: "操作", render: (r) => <Button variant="link" onClick={() => setSelected(r)}>详情</Button> },
        ]}
      />

      <Drawer open={Boolean(selected)} title={`执行详情 · ${selected?.id || ""}`} onClose={() => setSelected(null)}>
        {selected ? (
          <div className="col" style={{ gap: 16 }}>
            <Descriptions
              cols={2}
              items={[
                { label: "执行编号", value: <CopyText text={selected.id} /> },
                { label: "类型", value: selected.kind || selected.type },
                { label: "统一状态", value: <StatusDot status={selected.status} /> },
                { label: "发起人", value: selected.actor },
                { label: "开始时间", value: formatTime(selected.startedAt || selected.createdAt) },
                { label: "结束时间", value: formatTime(selected.finishedAt) },
              ]}
            />
            {(selected.status === "unconfirmed" || selected.status === "manual_intervention") ? (
              <div className="col" style={{ gap: 8 }}>
                <FormField label="核对 / 人工处理依据" required>
                  <Input value={reason} placeholder="填写核对结论与依据（写入不可变审计）" onChange={(e) => setReason(e.target.value)} />
                </FormField>
                <div style={{ display: "flex", gap: 8 }}>
                  <Button onClick={() => manualAction(selected.id, "reconcile")}>重新核对节点</Button>
                  <Button variant="primary" onClick={() => manualAction(selected.id, "confirm-succeeded")}>确认成功</Button>
                  <Button variant="danger-outline" onClick={() => manualAction(selected.id, "abandon")}>放弃执行</Button>
                </div>
              </div>
            ) : null}
            <CodeViewer language="json" code={JSON.stringify(selected, null, 2)} />
          </div>
        ) : null}
      </Drawer>
    </PageCard>
  );
}
