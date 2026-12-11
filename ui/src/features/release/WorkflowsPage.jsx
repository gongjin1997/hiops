// 编排流程（P6-07，DESIGN.md 7.14 + P5-06 DAG 分支故障隔离、重试续跑、受保护目标校验与交付计划步骤）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  DagGraph,
  DataTable,
  Drawer,
  FormField,
  Input,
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

export default function WorkflowsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState("runs"); // runs | templates
  const [selectedRun, setSelectedRun] = useState(null);
  const [tplOpen, setTplOpen] = useState(false);
  const [tplName, setTplName] = useState("");
  const [steps, setSteps] = useState([
    { key: "pre-deploy", kind: "release", target: "staging", after: "" },
    { key: "gate", kind: "checkpoint", target: "", after: "pre-deploy" },
    { key: "prod-delivery", kind: "delivery_plan", target: "production", after: "gate" },
  ]);

  const wfQ = useQuery(
    ["workflows", activeEnvId],
    () => api.get(envPath(activeEnvId, "/workflows")),
    { enabled: Boolean(activeEnvId), pollMs: 12000 },
  );

  const runDetailQ = useQuery(
    ["workflow-run", activeEnvId, selectedRun?.id],
    () => api.get(envPath(activeEnvId, `/workflows/runs/${encodeURIComponent(selectedRun.id)}`)),
    { enabled: Boolean(activeEnvId && selectedRun?.id), pollMs: 5000 },
  );

  const templates = normalizeList(wfQ.data?.templates);
  const runs = normalizeList(wfQ.data?.runs || wfQ.data);

  async function saveTemplate() {
    if (!tplName.trim()) {
      toast.warning("请填写编排模板名称");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/workflows/templates"), {
        name: tplName.trim(),
        steps: steps.map((s) => ({
          key: s.key.trim(),
          kind: s.kind,
          environment: s.target.trim() || undefined,
          after: s.after.split(/[,\s]+/).map((x) => x.trim()).filter(Boolean),
        })),
      });
      toast.success("编排模板已通过 DAG 无环校验并保存");
      setTplOpen(false);
      setTplName("");
      wfQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function runAction(runId, action) {
    try {
      await api.post(envPath(activeEnvId, `/workflows/runs/${encodeURIComponent(runId)}/actions/${action}`), {}, { idempotent: true });
      toast.success(`已触发编排动作：${action}`);
      runDetailQ.refetch();
      wfQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  const runSteps = normalizeList(runDetailQ.data?.steps);

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "runs", label: "编排运行", count: runs.length },
          { key: "templates", label: "编排模板", count: templates.length },
        ]}
      />
      <Toolbar
        updatedAt={wfQ.updatedAt}
        onRefresh={wfQ.refetch}
        right={<Button variant="primary" icon="plus" onClick={() => setTplOpen(true)}>新建编排模板</Button>}
      />

      {tab === "runs" ? (
        <DataTable
          loading={wfQ.loading}
          error={wfQ.error}
          onRetry={wfQ.refetch}
          rows={runs}
          emptyTitle="暂无编排运行"
          emptyDesc="创建编排模板或通过定时任务触发后，此处追踪 DAG 拓扑与分支隔离状态。"
          columns={[
            { key: "id", title: "运行编号", mono: true, render: (r) => <Button variant="link" onClick={() => setSelectedRun(r)}>{r.id}</Button> },
            { key: "templateName", title: "模板名称", render: (r) => <span className="name">{r.templateName || r.templateId || "—"}</span> },
            { key: "state", title: "状态", render: (r) => <StatusDot status={r.state || r.status} /> },
            { key: "createdAt", title: "开始时间", num: true, render: (r) => formatTime(r.createdAt) },
            {
              key: "actions",
              title: "操作",
              render: (r) => (
                <div className="actions">
                  <Button variant="link" onClick={() => setSelectedRun(r)}>拓扑详情</Button>
                  <Button variant="link" onClick={() => runAction(r.id, "retry")}>重试失败步</Button>
                  <Button variant="link" onClick={() => runAction(r.id, "resume")}>续跑</Button>
                </div>
              ),
            },
          ]}
        />
      ) : (
        <DataTable
          loading={wfQ.loading}
          rows={templates}
          emptyTitle="暂无编排模板"
          columns={[
            { key: "name", title: "模板名称", render: (r) => <span className="name">{r.name}</span> },
            { key: "revision", title: "不可变修订", mono: true, render: (r) => r.revision || "v1" },
            { key: "createdAt", title: "创建时间", num: true, render: (r) => formatTime(r.createdAt) },
            {
              key: "actions",
              title: "操作",
              render: (r) => (
                <Button
                  variant="link"
                  onClick={async () => {
                    try {
                      await api.post(envPath(activeEnvId, "/workflows/runs"), { templateId: r.id }, { idempotent: true });
                      toast.success("已发起编排运行");
                      setTab("runs");
                      wfQ.refetch();
                    } catch (err) { toast.error(err.message); }
                  }}
                >
                  立即运行
                </Button>
              ),
            },
          ]}
        />
      )}

      <Modal
        open={tplOpen}
        size="lg"
        title="新建编排模板（DAG 依赖校验）"
        onClose={() => setTplOpen(false)}
        footer={(
          <>
            <Button onClick={() => setTplOpen(false)}>取消</Button>
            <Button variant="primary" onClick={saveTemplate}>校验并保存</Button>
          </>
        )}
      >
        <div className="col" style={{ gap: 16 }}>
          <Alert tone="info">支持无环依赖（after 列表）、人工检查点、受保护目标变更验收及引用第 2 轨交付计划（delivery_plan）。</Alert>
          <FormField label="模板名称" required>
            <Input value={tplName} placeholder="例如：核心交易灰度发布流" onChange={(e) => setTplName(e.target.value)} />
          </FormField>
          <div>
            <div style={{ display: "flex", justifyContent: "space-between", marginBottom: 8 }}>
              <strong>步骤定义（DAG）</strong>
              <Button size="sm" icon="plus" onClick={() => setSteps((s) => [...s, { key: `step-${s.length + 1}`, kind: "release", target: "staging", after: "" }])}>添加步骤</Button>
            </div>
            {steps.map((s, idx) => (
              <div key={idx} className="row" style={{ marginBottom: 8, alignItems: "center" }}>
                <Input size="sm" value={s.key} placeholder="步骤 Key" onChange={(e) => setSteps(steps.map((x, i) => (i === idx ? { ...x, key: e.target.value } : x)))} />
                <Select
                  size="sm"
                  value={s.kind}
                  onChange={(e) => setSteps(steps.map((x, i) => (i === idx ? { ...x, kind: e.target.value } : x)))}
                  options={[
                    { value: "release", label: "软件发布" },
                    { value: "checkpoint", label: "人工检查点" },
                    { value: "change", label: "受保护变更" },
                    { value: "delivery_plan", label: "交付计划" },
                  ]}
                />
                <Input size="sm" value={s.target} placeholder="部署目标" onChange={(e) => setSteps(steps.map((x, i) => (i === idx ? { ...x, target: e.target.value } : x)))} />
                <Input size="sm" value={s.after} placeholder="依赖 after（逗号）" onChange={(e) => setSteps(steps.map((x, i) => (i === idx ? { ...x, after: e.target.value } : x)))} />
                <Button size="sm" variant="text" onClick={() => setSteps(steps.filter((_, i) => i !== idx))}>删除</Button>
              </div>
            ))}
          </div>
        </div>
      </Modal>

      <Drawer
        open={Boolean(selectedRun)}
        title={`编排运行拓扑 · ${selectedRun?.id || ""}`}
        onClose={() => setSelectedRun(null)}
        footer={selectedRun ? (
          <>
            <Button onClick={() => runAction(selectedRun.id, "retry")}>重试失败步骤</Button>
            <Button variant="primary" onClick={() => runAction(selectedRun.id, "resume")}>从失败处续跑</Button>
          </>
        ) : null}
      >
        <div className="col fill" style={{ gap: 16 }}>
          <DagGraph
            columns={[{
              id: "wf",
              name: selectedRun?.templateName || "编排步骤",
              nodes: runSteps.map((st) => ({
                id: st.stepKey || st.key || st.id,
                name: st.stepKey || st.key,
                kind: st.kind,
                status: st.state || st.status,
                after: st.after,
              })),
            }]}
            edges={runSteps.flatMap((st) => (st.after || []).map((dep) => ({ from: dep, to: st.stepKey || st.key })))}
          />
        </div>
      </Drawer>
    </PageCard>
  );
}
