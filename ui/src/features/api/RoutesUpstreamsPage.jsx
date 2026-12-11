// 接口路由与上游服务登记（P6-12，DESIGN.md 7.10 & P4-10 闭环）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  Tabs,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { normalizeList } from "../../lib/format";

export default function RoutesUpstreamsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState("upstreams"); // upstreams | routers
  const [upOpen, setUpOpen] = useState(false);
  const [upForm, setUpForm] = useState({ name: "", baseUrl: "https://", timeoutMs: "5000", healthPath: "/healthz" });
  const [rtOpen, setRtOpen] = useState(false);
  const [rtForm, setRtForm] = useState({ name: "", upstreamId: "", pathPrefix: "/api" });

  const upQ = useQuery(["gw-upstreams", activeEnvId], () => api.get(envPath(activeEnvId, "/gateway/upstreams")), { enabled: Boolean(activeEnvId) });
  const rtQ = useQuery(["gw-routers", activeEnvId], () => api.get(envPath(activeEnvId, "/gateway/routers")), { enabled: Boolean(activeEnvId) && tab === "routers" });

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "upstreams", label: "上游服务", count: normalizeList(upQ.data).length },
          { key: "routers", label: "接口路由", count: normalizeList(rtQ.data).length },
        ]}
      />
      {tab === "upstreams" ? (
        <>
          <Toolbar updatedAt={upQ.updatedAt} onRefresh={upQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setUpOpen(true)}>登记上游服务</Button>} />
          <div style={{ padding: "0 24px 12px" }}>
            <Alert tone="info">环境级上游服务强制使用 HTTPS 并遵循出站安全策略；被接口路由引用时禁止删除。</Alert>
          </div>
          <DataTable
            loading={upQ.loading}
            error={upQ.error}
            onRetry={upQ.refetch}
            rows={normalizeList(upQ.data)}
            emptyTitle="暂无登记的上游服务"
            columns={[
              { key: "name", title: "上游名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "baseUrl", title: "地址", mono: true, render: (r) => r.baseUrl || r.endpoint },
              { key: "timeoutMs", title: "超时（ms）", num: true },
              { key: "healthPath", title: "健康检查路径", mono: true },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <Button variant="link" className="danger-text" onClick={async () => {
                    try {
                      await api.del(envPath(activeEnvId, `/gateway/upstreams/${encodeURIComponent(r.id)}`));
                      upQ.refetch();
                      toast.success("已删除上游服务");
                    } catch (err) { toast.error(err.message); }
                  }}>删除</Button>
                ),
              },
            ]}
          />
        </>
      ) : (
        <>
          <Toolbar updatedAt={rtQ.updatedAt} onRefresh={rtQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setRtOpen(true)}>新建路由</Button>} />
          <DataTable
            loading={rtQ.loading}
            error={rtQ.error}
            onRetry={rtQ.refetch}
            rows={normalizeList(rtQ.data)}
            emptyTitle="暂无接口路由"
            columns={[
              { key: "name", title: "路由名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "upstreamId", title: "上游标识", mono: true },
              { key: "pathPrefix", title: "路径前缀", mono: true },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <Button variant="link" className="danger-text" onClick={async () => {
                    try {
                      await api.del(envPath(activeEnvId, `/gateway/routers/${encodeURIComponent(r.id)}`));
                      rtQ.refetch();
                      toast.success("已删除路由");
                    } catch (err) { toast.error(err.message); }
                  }}>删除</Button>
                ),
              },
            ]}
          />
        </>
      )}

      <Modal open={upOpen} title="登记上游服务" onClose={() => setUpOpen(false)} footer={<><Button onClick={() => setUpOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/gateway/upstreams"), { ...upForm, timeoutMs: Number(upForm.timeoutMs) || 5000 });
          toast.success("上游服务已登记");
          setUpOpen(false);
          upQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="上游名称" required><Input value={upForm.name} onChange={(e) => setUpForm({ ...upForm, name: e.target.value })} /></FormField>
        <FormField label="上游 HTTPS 地址" required><Input value={upForm.baseUrl} onChange={(e) => setUpForm({ ...upForm, baseUrl: e.target.value })} /></FormField>
        <FormField label="超时（毫秒）"><Input type="number" value={upForm.timeoutMs} onChange={(e) => setUpForm({ ...upForm, timeoutMs: e.target.value })} /></FormField>
        <FormField label="健康检查路径"><Input value={upForm.healthPath} onChange={(e) => setUpForm({ ...upForm, healthPath: e.target.value })} /></FormField>
      </Modal>

      <Modal open={rtOpen} title="新建接口路由" onClose={() => setRtOpen(false)} footer={<><Button onClick={() => setRtOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/gateway/routers"), rtForm);
          toast.success("接口路由已保存");
          setRtOpen(false);
          rtQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="路由名称" required><Input value={rtForm.name} onChange={(e) => setRtForm({ ...rtForm, name: e.target.value })} /></FormField>
        <FormField label="上游服务 ID" required><Input value={rtForm.upstreamId} onChange={(e) => setRtForm({ ...rtForm, upstreamId: e.target.value })} /></FormField>
        <FormField label="路径前缀"><Input value={rtForm.pathPrefix} onChange={(e) => setRtForm({ ...rtForm, pathPrefix: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
