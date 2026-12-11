// 进程管理与动态分组（P6-09，DESIGN.md 7.10，含动态分组实时主机命中预览）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { normalizeList } from "../../lib/format";

export function ProcessesPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ name: "", protocol: "tcp", port: "8080", matchRule: "" });

  const q = useQuery(["cmdb-processes", activeEnvId], () => api.get(envPath(activeEnvId, "/cmdb/processes")), { enabled: Boolean(activeEnvId) });

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>登记进程</Button>} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无登记进程"
        columns={[
          { key: "name", title: "进程名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "protocol", title: "协议", render: (r) => <Tag>{(r.protocol || "tcp").toUpperCase()}</Tag> },
          { key: "port", title: "监听端口", mono: true },
          { key: "matchRule", title: "匹配规则", mono: true },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(envPath(activeEnvId, `/cmdb/processes/${encodeURIComponent(r.id)}`));
                  q.refetch();
                  toast.success("已删除进程");
                } catch (err) { toast.error(err.message); }
              }}>删除</Button>
            ),
          },
        ]}
      />
      <Modal open={open} title="登记进程模板" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/cmdb/processes"), form);
          toast.success("进程已登记");
          setOpen(false);
          q.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="进程名" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="协议"><Input value={form.protocol} onChange={(e) => setForm({ ...form, protocol: e.target.value })} /></FormField>
        <FormField label="端口"><Input value={form.port} onChange={(e) => setForm({ ...form, port: e.target.value })} /></FormField>
        <FormField label="匹配规则"><Input value={form.matchRule} onChange={(e) => setForm({ ...form, matchRule: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}

export function DynamicGroupsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ name: "", matchField: "name", matchPattern: "" });

  const q = useQuery(["cmdb-groups", activeEnvId], () => api.get(envPath(activeEnvId, "/cmdb/dynamic-groups")), { enabled: Boolean(activeEnvId) });

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>新建动态分组</Button>} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无动态分组"
        columns={[
          { key: "name", title: "分组名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "matchField", title: "匹配字段", mono: true },
          { key: "matchPattern", title: "匹配条件", mono: true },
          {
            key: "matchedHosts",
            title: "实时命中主机预览",
            render: (r) => Array.isArray(r.matchedHosts) && r.matchedHosts.length > 0
              ? `${r.matchedHosts.length} 台（${r.matchedHosts.slice(0, 3).join(", ")}）`
              : "0 台",
          },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(envPath(activeEnvId, `/cmdb/dynamic-groups/${encodeURIComponent(r.id)}`));
                  q.refetch();
                  toast.success("已删除动态分组");
                } catch (err) { toast.error(err.message); }
              }}>删除</Button>
            ),
          },
        ]}
      />
      <Modal open={open} title="新建动态分组" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/cmdb/dynamic-groups"), form);
          toast.success("动态分组已保存并计算实时主机匹配");
          setOpen(false);
          q.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="分组名称" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="匹配字段" required><Input value={form.matchField} placeholder="name / address / environment" onChange={(e) => setForm({ ...form, matchField: e.target.value })} /></FormField>
        <FormField label="匹配模式" required><Input value={form.matchPattern} placeholder="app-" onChange={(e) => setForm({ ...form, matchPattern: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
