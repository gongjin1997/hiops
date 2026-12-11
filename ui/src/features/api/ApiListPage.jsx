// 接口列表（P6-12，DESIGN.md 7.10：接口规则 CRUD、对外授权配置、在线调用测试）。
import React, { useState } from "react";
import {
  Button,
  CodeViewer,
  DataTable,
  Drawer,
  FormField,
  Input,
  Modal,
  PageCard,
  Select,
  Switch,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { normalizeList } from "../../lib/format";

export default function ApiListPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ name: "", appId: "demo-app", routerId: "", path: "/v1/health", method: "GET", needAuthorize: false });
  const [testTarget, setTestTarget] = useState(null);
  const [testResult, setTestResult] = useState(null);

  const rulesQ = useQuery(["gw-rules", activeEnvId], () => api.get(envPath(activeEnvId, "/gateway/rules")), { enabled: Boolean(activeEnvId) });
  const routersQ = useQuery(["gw-routers-opt", activeEnvId], () => api.get(envPath(activeEnvId, "/gateway/routers")).catch(() => []), { enabled: Boolean(activeEnvId) && open });

  async function saveRule() {
    if (!form.name.trim() || !form.path.trim()) {
      toast.warning("请填写接口名称和路径");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/gateway/rules"), form);
      toast.success("接口规则已保存");
      setOpen(false);
      rulesQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function runTest(rule) {
    setTestTarget(rule);
    setTestResult(null);
    try {
      const res = await api.get(envPath(activeEnvId, `/gateway/invoke/${encodeURIComponent(rule.id || rule.name)}`));
      setTestResult(res);
    } catch (err) {
      setTestResult({ error: err.message, status: err.status });
    }
  }

  return (
    <PageCard>
      <Toolbar updatedAt={rulesQ.updatedAt} onRefresh={rulesQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>新建接口规则</Button>} />
      <DataTable
        loading={rulesQ.loading}
        error={rulesQ.error}
        onRetry={rulesQ.refetch}
        rows={normalizeList(rulesQ.data)}
        emptyTitle="暂无接口转发规则"
        columns={[
          { key: "name", title: "接口名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "method", title: "方法", render: (r) => <Tag tone="info">{r.method || "GET"}</Tag> },
          { key: "path", title: "请求路径", mono: true, render: (r) => r.path || r.requestPath || "—" },
          { key: "appId", title: "所属应用" },
          { key: "needAuthorize", title: "对外授权", render: (r) => <Tag tone={r.needAuthorize ? "warning" : "neutral"}>{r.needAuthorize ? "需授权" : "免授权"}</Tag> },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <div className="actions">
                <Button variant="link" onClick={() => runTest(r)}>测试调用</Button>
                <Button variant="link" className="danger-text" onClick={async () => {
                  try {
                    await api.del(envPath(activeEnvId, `/gateway/rules/${encodeURIComponent(r.id)}`));
                    rulesQ.refetch();
                    toast.success("已删除接口规则");
                  } catch (err) { toast.error(err.message); }
                }}>删除</Button>
              </div>
            ),
          },
        ]}
      />
      <Modal open={open} title="新建接口规则" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={saveRule}>保存</Button></>}>
        <FormField label="接口名称" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="所属应用" required><Input value={form.appId} onChange={(e) => setForm({ ...form, appId: e.target.value })} /></FormField>
        <FormField label="关联路由">
          <Select value={form.routerId} placeholder="选择路由" onChange={(e) => setForm({ ...form, routerId: e.target.value })} options={normalizeList(routersQ.data).map((rt) => ({ value: rt.id, label: rt.name || rt.id }))} />
        </FormField>
        <FormField label="请求方法"><Select value={form.method} onChange={(e) => setForm({ ...form, method: e.target.value })} options={[{ value: "GET", label: "GET" }, { value: "POST", label: "POST" }, { value: "PUT", label: "PUT" }]} /></FormField>
        <FormField label="请求路径" required><Input value={form.path} onChange={(e) => setForm({ ...form, path: e.target.value })} /></FormField>
        <FormField label="对外授权"><Switch checked={form.needAuthorize} onChange={(v) => setForm({ ...form, needAuthorize: v })} label="仅允许授权应用或服务账号调用" /></FormField>
      </Modal>
      <Drawer open={Boolean(testTarget)} title={`接口测试 · ${testTarget?.name || ""}`} onClose={() => setTestTarget(null)}>
        <CodeViewer language="json" code={JSON.stringify(testResult || { status: "正在请求…" }, null, 2)} />
      </Drawer>
    </PageCard>
  );
}
