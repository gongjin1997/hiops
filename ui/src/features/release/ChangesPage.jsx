// 变更管理（P6-06，DESIGN.md 7.12 / 20-change.png + P5-05 计划摘要外壳防篡改、重试本批/放弃剩余批次）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  CopyText,
  DataTable,
  Descriptions,
  Drawer,
  FormField,
  Input,
  Modal,
  PageCard,
  Select,
  StatusDot,
  Tag,
  TextArea,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function ChangesPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [selected, setSelected] = useState(null);
  const [createOpen, setCreateOpen] = useState(false);
  const [form, setForm] = useState({
    title: "",
    application: "demo-app",
    environment: "production",
    planKind: "delivery_plan",
    planRef: "",
    reason: "",
    acceptance: "全部节点健康检查通过且无告警",
  });
  const [actionNote, setActionNote] = useState("");

  const changesQ = useQuery(
    ["changes", activeEnvId],
    () => api.get(envPath(activeEnvId, "/changes")),
    { enabled: Boolean(activeEnvId), pollMs: 12000 },
  );

  async function createChange() {
    if (!form.title.trim() || !form.acceptance.trim()) {
      toast.warning("请填写变更标题和验收标准");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/changes"), {
        title: form.title.trim(),
        application: form.application.trim(),
        environment: form.environment.trim(),
        planKind: form.planKind,
        planRef: form.planRef.trim() || undefined,
        reason: form.reason.trim(),
        acceptance: form.acceptance.trim(),
      }, { idempotent: true });
      toast.success("变更单已提交，等待另一位审批人批准");
      setCreateOpen(false);
      changesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function runAction(changeId, action) {
    try {
      const path = action === "retry-batch" || action === "abandon-remaining"
        ? `/changes/${encodeURIComponent(changeId)}/actions/${action}`
        : `/changes/${encodeURIComponent(changeId)}/actions`;
      const body = action === "retry-batch" || action === "abandon-remaining"
        ? { reason: actionNote.trim() || "操作员确认" }
        : { action, note: actionNote.trim() || "确认执行", reason: actionNote.trim() || "确认执行" };
      await api.post(envPath(activeEnvId, path), body, { idempotent: true });
      toast.success(`已执行变更动作：${action}`);
      setActionNote("");
      changesQ.refetch();
      if (selected?.id === changeId) {
        const latest = await api.get(envPath(activeEnvId, `/changes/${encodeURIComponent(changeId)}`)).catch(() => null);
        if (latest) setSelected(latest);
      }
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar
        updatedAt={changesQ.updatedAt}
        onRefresh={changesQ.refetch}
        refreshing={changesQ.refreshing}
        right={<Button variant="primary" icon="plus" onClick={() => setCreateOpen(true)}>新建变更单</Button>}
      />
      <DataTable
        loading={changesQ.loading}
        error={changesQ.error}
        onRetry={changesQ.refetch}
        rows={normalizeList(changesQ.data)}
        emptyTitle="暂无变更单"
        emptyDesc="受保护部署目标上的发布、交付计划或编排须经变更审批与分批放行。"
        columns={[
          { key: "title", title: "变更名称", render: (r) => <Button variant="link" onClick={() => setSelected(r)}>{r.title || r.id}</Button> },
          { key: "environment", title: "受保护目标", render: (r) => <Tag tone="error">{r.environment}</Tag> },
          { key: "planKind", title: "关联计划", render: (r) => <Tag>{r.planKind || "release"}</Tag> },
          { key: "planDigest", title: "计划摘要", render: (r) => <CopyText text={r.planDigest} truncate /> },
          { key: "state", title: "状态", render: (r) => <StatusDot status={r.state || r.status} /> },
          { key: "createdAt", title: "创建时间", num: true, render: (r) => formatTime(r.createdAt) },
          { key: "actions", title: "操作", render: (r) => <Button variant="link" onClick={() => setSelected(r)}>详情</Button> },
        ]}
      />

      <Modal
        open={createOpen}
        title="新建受保护目标变更单"
        onClose={() => setCreateOpen(false)}
        footer={(
          <>
            <Button onClick={() => setCreateOpen(false)}>取消</Button>
            <Button variant="primary" onClick={createChange}>提交变更</Button>
          </>
        )}
      >
        <FormField label="变更名称" required><Input value={form.title} onChange={(e) => setForm({ ...form, title: e.target.value })} /></FormField>
        <FormField label="应用与目标" required>
          <div className="row">
            <Input value={form.application} placeholder="应用" onChange={(e) => setForm({ ...form, application: e.target.value })} />
            <Input value={form.environment} placeholder="目标（如 production）" onChange={(e) => setForm({ ...form, environment: e.target.value })} />
          </div>
        </FormField>
        <FormField label="关联计划类型">
          <Select
            value={form.planKind}
            onChange={(e) => setForm({ ...form, planKind: e.target.value })}
            options={[
              { value: "delivery_plan", label: "交付计划（Track-2）" },
              { value: "release", label: "软件发布" },
              { value: "workflow_run", label: "编排运行" },
              { value: "ops_job", label: "高危运维作业" },
            ]}
          />
        </FormField>
        <FormField label="计划编号"><Input value={form.planRef} placeholder="关联交付工程或发布编号" onChange={(e) => setForm({ ...form, planRef: e.target.value })} /></FormField>
        <FormField label="变更理由" required><TextArea value={form.reason} onChange={(e) => setForm({ ...form, reason: e.target.value })} /></FormField>
        <FormField label="验收标准" required><Input value={form.acceptance} onChange={(e) => setForm({ ...form, acceptance: e.target.value })} /></FormField>
      </Modal>

      <Drawer
        open={Boolean(selected)}
        title={`变更详情 · ${selected?.title || selected?.id || ""}`}
        onClose={() => setSelected(null)}
      >
        {selected ? (
          <div className="col" style={{ gap: 16 }}>
            <Alert tone="info" title="计划摘要审批保护">
              变更批准后立即锁定计划 SHA-256 摘要，执行时核对完全一致方能放行；修改计划须重新提交审批。
            </Alert>
            <Descriptions
              cols={2}
              items={[
                { label: "变更单号", value: <CopyText text={selected.id} /> },
                { label: "状态", value: <StatusDot status={selected.state || selected.status} /> },
                { label: "计划摘要", value: <CopyText text={selected.planDigest} truncate /> },
                { label: "已批准摘要", value: <CopyText text={selected.approvedDigest} truncate /> },
                { label: "变更理由", value: selected.reason },
                { label: "验收标准", value: selected.acceptance },
              ]}
            />
            <FormField label="操作说明 / 依据">
              <Input value={actionNote} placeholder="填写审批、放行、重试或验收依据" onChange={(e) => setActionNote(e.target.value)} />
            </FormField>
            <div style={{ display: "flex", flexWrap: "wrap", gap: 8 }}>
              <Button variant="primary" onClick={() => runAction(selected.id, "approve")}>批准</Button>
              <Button onClick={() => runAction(selected.id, "release_next_batch")}>放行下一批</Button>
              <Button onClick={() => runAction(selected.id, "retry-batch")}>重试本批</Button>
              <Button onClick={() => runAction(selected.id, "abandon-remaining")}>放弃剩余批次</Button>
              <Button variant="primary" onClick={() => runAction(selected.id, "accept")}>确认验收</Button>
              <Button variant="danger-outline" onClick={() => runAction(selected.id, "reject")}>驳回</Button>
            </div>
          </div>
        ) : null}
      </Drawer>
    </PageCard>
  );
}
