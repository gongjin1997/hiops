// 告警事件（P6-13，DESIGN.md 7.16：筛选、接手、关闭与处理说明）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  StatusDot,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function AlertsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [actionItem, setActionItem] = useState(null); // { incident, action }
  const [note, setNote] = useState("");

  const q = useQuery(["incidents", activeEnvId], () => api.get(envPath(activeEnvId, "/incidents")), { enabled: Boolean(activeEnvId), pollMs: 15000 });

  async function submitAction() {
    if (!actionItem) return;
    try {
      await api.post(envPath(activeEnvId, `/incidents/${encodeURIComponent(actionItem.incident.id)}/actions`), {
        action: actionItem.action,
        note: note.trim() || "运维确认处理",
      });
      toast.success(actionItem.action === "acknowledge" ? "已接手告警事件" : "已关闭告警事件");
      setActionItem(null);
      setNote("");
      q.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无告警事件"
        emptyDesc="当服务检查连续失败或节点失联时将自动生成告警事件。"
        columns={[
          { key: "severity", title: "级别", render: (r) => <Tag tone={r.severity === "critical" ? "error" : "warning"}>{r.severity || "warning"}</Tag> },
          { key: "title", title: "告警标题", render: (r) => <span className="name">{r.title || r.summary || r.id}</span> },
          { key: "source", title: "来源", mono: true },
          { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
          { key: "createdAt", title: "发生时间", num: true, render: (r) => formatTime(r.createdAt) },
          {
            key: "actions",
            title: "操作",
            render: (r) => r.status !== "closed" ? (
              <div className="actions">
                <Button variant="link" onClick={() => setActionItem({ incident: r, action: "acknowledge" })}>接手</Button>
                <Button variant="link" onClick={() => setActionItem({ incident: r, action: "close" })}>关闭</Button>
              </div>
            ) : "—",
          },
        ]}
      />
      <Modal
        open={Boolean(actionItem)}
        size="sm"
        title={actionItem?.action === "acknowledge" ? "接手告警事件" : "关闭告警事件"}
        onClose={() => setActionItem(null)}
        footer={<><Button onClick={() => setActionItem(null)}>取消</Button><Button variant="primary" onClick={submitAction}>确认</Button></>}
      >
        <FormField label="处理说明" required><Input value={note} placeholder="填写根因定位或恢复说明" onChange={(e) => setNote(e.target.value)} /></FormField>
      </Modal>
    </PageCard>
  );
}
