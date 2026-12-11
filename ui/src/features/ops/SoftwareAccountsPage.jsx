// 软件仓库（唯一制品库）与执行账号（密文加密只写不读，P6-11，DESIGN.md 7.10）。
import React, { useState } from "react";
import {
  Button,
  CopyText,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  Select,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatBytes, formatTime, normalizeList } from "../../lib/format";

export function SoftwareRepoPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ name: "", version: "1.0.0", appId: "demo-app", artifactType: "package" });

  const q = useQuery(["software-artifacts", activeEnvId], () => api.get(envPath(activeEnvId, "/software-artifacts")), { enabled: Boolean(activeEnvId) });

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>登记制品</Button>} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="软件仓库暂无制品"
        columns={[
          { key: "name", title: "名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "artifactType", title: "类型", render: (r) => <Tag>{r.artifactType || "package"}</Tag> },
          { key: "version", title: "版本", mono: true },
          { key: "appId", title: "所属应用" },
          { key: "sizeBytes", title: "大小", num: true, render: (r) => formatBytes(r.sizeBytes || r.size) },
          { key: "digest", title: "摘要", render: (r) => <CopyText text={r.digest || r.sha256} truncate /> },
          { key: "createdAt", title: "上传时间", num: true, render: (r) => formatTime(r.createdAt) },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(envPath(activeEnvId, `/software-artifacts/${encodeURIComponent(r.id)}`));
                  q.refetch();
                  toast.success("已删除制品");
                } catch (err) { toast.error(err.message); }
              }}>删除</Button>
            ),
          },
        ]}
      />
      <Modal open={open} title="登记软件制品" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/software-artifacts"), form);
          toast.success("软件制品已入库");
          setOpen(false);
          q.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="制品名称" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="版本" required><Input value={form.version} onChange={(e) => setForm({ ...form, version: e.target.value })} /></FormField>
        <FormField label="所属应用" required><Input value={form.appId} onChange={(e) => setForm({ ...form, appId: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}

export function OpsAccountsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ name: "", username: "", authKind: "os_user", secret: "", description: "" });

  const q = useQuery(["ops-accounts", activeEnvId], () => api.get(envPath(activeEnvId, "/ops/accounts")), { enabled: Boolean(activeEnvId) });

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>新建执行账号</Button>} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无执行账号"
        columns={[
          { key: "name", title: "账号名", render: (r) => <span className="name">{r.name}</span> },
          { key: "username", title: "系统用户名", mono: true },
          { key: "authKind", title: "认证方式", render: (r) => <Tag>{r.authKind || "os_user"}</Tag> },
          { key: "hasSecret", title: "凭据", render: (r) => <Tag tone={r.hasSecret ? "success" : "neutral"}>{r.hasSecret ? "已设置" : "无需凭据"}</Tag> },
          { key: "description", title: "说明" },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(envPath(activeEnvId, `/ops/accounts/${encodeURIComponent(r.id)}`));
                  q.refetch();
                  toast.success("已删除执行账号");
                } catch (err) { toast.error(err.message); }
              }}>删除</Button>
            ),
          },
        ]}
      />
      <Modal open={open} title="新建执行账号" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/ops/accounts"), form);
          toast.success("执行账号已加密保存");
          setOpen(false);
          setForm({ name: "", username: "", authKind: "os_user", secret: "", description: "" });
          q.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="账号显示名" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="系统用户名" required><Input value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} /></FormField>
        <FormField label="认证方式">
          <Select
            value={form.authKind}
            onChange={(e) => setForm({ ...form, authKind: e.target.value })}
            options={[
              { value: "os_user", label: "本机系统用户（无密码）" },
              { value: "password", label: "口令认证（密文加密）" },
              { value: "ssh_key", label: "SSH 私钥（密文加密）" },
            ]}
          />
        </FormField>
        {form.authKind !== "os_user" ? (
          <FormField label="凭据（只写不读）" required><Input type="password" value={form.secret} onChange={(e) => setForm({ ...form, secret: e.target.value })} /></FormField>
        ) : null}
        <FormField label="说明" optional><Input value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
