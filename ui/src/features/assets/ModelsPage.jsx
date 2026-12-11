// 资产模型（P6-09，DESIGN.md 7.10）。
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

export default function ModelsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ name: "", code: "", groupName: "基础架构", description: "" });

  const q = useQuery(["cmdb-models", activeEnvId], () => api.get(envPath(activeEnvId, "/cmdb/models")), { enabled: Boolean(activeEnvId) });

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>新建资产模型</Button>} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无自定义资产模型"
        columns={[
          { key: "name", title: "模型名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "code", title: "模型编码", mono: true },
          { key: "groupName", title: "分组", render: (r) => <Tag>{r.groupName || "默认"}</Tag> },
          { key: "description", title: "说明" },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(envPath(activeEnvId, `/cmdb/models/${encodeURIComponent(r.id)}`));
                  q.refetch();
                  toast.success("已删除资产模型");
                } catch (err) { toast.error(err.message); }
              }}>删除</Button>
            ),
          },
        ]}
      />
      <Modal open={open} title="新建资产模型" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/cmdb/models"), form);
          toast.success("资产模型已创建");
          setOpen(false);
          q.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="模型名称" required><Input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="模型编码" required><Input value={form.code} onChange={(e) => setForm({ ...form, code: e.target.value })} /></FormField>
        <FormField label="分组"><Input value={form.groupName} onChange={(e) => setForm({ ...form, groupName: e.target.value })} /></FormField>
        <FormField label="说明" optional><Input value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
