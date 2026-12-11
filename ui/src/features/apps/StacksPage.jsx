// 部署堆栈与堆栈运维页签（P6-08，DESIGN.md 7.5 / 09-stack-new.png & 10-stack-run.png，自动通道无“运行系统”字段）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  DataTable,
  Descriptions,
  Drawer,
  FormField,
  Input,
  LogViewer,
  Modal,
  PageCard,
  Select,
  StatusDot,
  Tabs,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function StacksPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [createOpen, setCreateOpen] = useState(false);
  const [selected, setSelected] = useState(null);
  const [detailTab, setDetailTab] = useState("logs"); // logs | ops
  const [stackName, setStackName] = useState(() => `job-${new Date().toISOString().replace(/[-:T.Z]/g, "").slice(0, 14)}`);
  const [templateId, setTemplateId] = useState("");
  const [timeoutSec, setTimeoutSec] = useState("6000");

  const stacksQ = useQuery(
    ["deploy-stacks", activeEnvId],
    () => api.get(envPath(activeEnvId, "/deploy/stacks")),
    { enabled: Boolean(activeEnvId), pollMs: 10000 },
  );
  const tplsQ = useQuery(
    ["deploy-stacks-tpls", activeEnvId],
    () => api.get(envPath(activeEnvId, "/deploy/templates")),
    { enabled: Boolean(activeEnvId) && createOpen },
  );
  const logsQ = useQuery(
    ["deploy-stack-logs", activeEnvId, selected?.id],
    () => api.get(envPath(activeEnvId, `/deploy/stacks/${encodeURIComponent(selected.id)}/logs`)).catch(() => ({ events: [] })),
    { enabled: Boolean(activeEnvId && selected?.id && detailTab === "logs"), pollMs: 4000 },
  );
  const opsQ = useQuery(
    ["deploy-stack-ops", activeEnvId, selected?.id],
    () => api.get(envPath(activeEnvId, `/deploy/stacks/${encodeURIComponent(selected.id)}/ops`)).catch(() => ({})),
    { enabled: Boolean(activeEnvId && selected?.id && detailTab === "ops") },
  );

  async function createStack() {
    if (!stackName.trim() || !templateId) {
      toast.warning("请填写堆栈名称并选择部署模板");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/deploy/stacks"), {
        name: stackName.trim(),
        templateId,
        timeoutSeconds: Number(timeoutSec) || 6000,
      }, { idempotent: true });
      toast.success("部署堆栈已提交至执行内核");
      setCreateOpen(false);
      stacksQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function stackAction(id, action) {
    try {
      await api.post(envPath(activeEnvId, `/deploy/stacks/${encodeURIComponent(id)}/actions/${action}`), {});
      toast.success(`已执行堆栈动作：${action}`);
      stacksQ.refetch();
      logsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  const logLines = normalizeList(logsQ.data?.events || logsQ.data?.logs || logsQ.data).map((e) =>
    typeof e === "string" ? e : `[${formatTime(e.createdAt)}] ${e.eventType || e.type || "event"} ${e.message || JSON.stringify(e.payload || e)}`,
  );

  const opsCommands = normalizeList(opsQ.data?.commands);

  return (
    <PageCard>
      <Toolbar
        updatedAt={stacksQ.updatedAt}
        onRefresh={stacksQ.refetch}
        right={<Button variant="primary" icon="plus" onClick={() => setCreateOpen(true)}>创建堆栈</Button>}
      />
      <DataTable
        loading={stacksQ.loading}
        error={stacksQ.error}
        onRetry={stacksQ.refetch}
        rows={normalizeList(stacksQ.data)}
        emptyTitle="暂无部署堆栈"
        columns={[
          { key: "name", title: "堆栈名称", render: (r) => <Button variant="link" onClick={() => { setSelected(r); setDetailTab("logs"); }}>{r.name}</Button> },
          { key: "templateId", title: "模板与版本", mono: true, render: (r) => r.templateName ? `${r.templateName} · ${r.templateVersion || ""}` : r.templateId || "—" },
          { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
          { key: "createdAt", title: "开始时间", num: true, render: (r) => formatTime(r.createdAt) },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <div className="actions">
                <Button variant="link" onClick={() => { setSelected(r); setDetailTab("logs"); }}>执行详情</Button>
                <Button variant="link" onClick={() => { setSelected(r); setDetailTab("ops"); }}>运维</Button>
                <Button variant="link" onClick={() => stackAction(r.id, "retry")}>重试</Button>
                <Button variant="link" className="danger-text" onClick={() => stackAction(r.id, "cancel")}>终止</Button>
              </div>
            ),
          },
        ]}
      />

      <Modal
        open={createOpen}
        title="创建部署堆栈"
        onClose={() => setCreateOpen(false)}
        footer={<><Button onClick={() => setCreateOpen(false)}>取消</Button><Button variant="primary" onClick={createStack}>保存并执行</Button></>}
      >
        <Alert tone="info" className="field">每台目标主机将按在线通道自动选择 Go Agent 或 Salt 主控，无需手动指定运行系统。</Alert>
        <FormField label="堆栈名称" required><Input value={stackName} onChange={(e) => setStackName(e.target.value)} /></FormField>
        <FormField label="部署模板" required>
          <Select
            value={templateId}
            placeholder="选择模板"
            onChange={(e) => setTemplateId(e.target.value)}
            options={normalizeList(tplsQ.data).map((t) => ({ value: t.id, label: `${t.name} (${t.version || "1.0.0"})` }))}
          />
        </FormField>
        <FormField label="单步超时（秒）"><Input type="number" value={timeoutSec} onChange={(e) => setTimeoutSec(e.target.value)} /></FormField>
      </Modal>

      <Drawer
        open={Boolean(selected)}
        title={`堆栈详情 · ${selected?.name || ""}`}
        onClose={() => setSelected(null)}
      >
        {selected ? (
          <div className="col fill" style={{ gap: 16 }}>
            <Descriptions
              cols={2}
              items={[
                { label: "堆栈编号", value: selected.id, mono: true },
                { label: "状态", value: <StatusDot status={selected.status} /> },
                { label: "执行内核运行", value: selected.executionRunId || "—", mono: true },
                { label: "创建时间", value: formatTime(selected.createdAt) },
              ]}
            />
            <Tabs
              activeKey={detailTab}
              onChange={setDetailTab}
              items={[{ key: "logs", label: "执行日志" }, { key: "ops", label: "堆栈运维" }]}
            />
            {detailTab === "logs" ? (
              <div className="card stack fill" style={{ minHeight: 280 }}>
                <LogViewer lines={logLines} emptyText="暂无堆栈执行日志" />
              </div>
            ) : (
              <div className="col" style={{ gap: 16 }}>
                <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
                  <Button
                    variant="primary"
                    onClick={async () => {
                      try {
                        await api.post(envPath(activeEnvId, `/deploy/stacks/${encodeURIComponent(selected.id)}/ops/status/check`), {});
                        toast.success("已触发堆栈状态检查");
                        opsQ.refetch();
                      } catch (err) { toast.error(err.message); }
                    }}
                  >
                    立即执行状态检查
                  </Button>
                  {opsCommands.map((cmd) => (
                    <Button
                      key={cmd.name}
                      onClick={async () => {
                        try {
                          await api.post(envPath(activeEnvId, `/deploy/stacks/${encodeURIComponent(selected.id)}/ops/commands/${encodeURIComponent(cmd.name)}/run`), {});
                          toast.success(`已执行运维命令：${cmd.name}`);
                        } catch (err) { toast.error(err.message); }
                      }}
                    >
                      {cmd.name}
                    </Button>
                  ))}
                </div>
                {opsCommands.length === 0 ? (
                  <Alert tone="info">此模板尚未配置堆栈运维命令，可在模板编辑页“堆栈运维”页签添加已批准脚本命令。</Alert>
                ) : null}
              </div>
            )}
          </div>
        ) : null}
      </Drawer>
    </PageCard>
  );
}
