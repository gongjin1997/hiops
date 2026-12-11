// 数据字典（P6-10，DESIGN.md 7.10 + P4-06 唯一字典表按 platform / delivery 空间隔离）。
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
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { normalizeList } from "../../lib/format";

export default function DictionariesPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [space, setSpace] = useState("platform"); // platform | delivery
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ category: "", code: "", content: "", description: "" });

  const q = useQuery(
    ["dictionaries", activeEnvId, space],
    () => api.get(envPath(activeEnvId, "/dictionaries"), { query: { namespace: space } }),
    { enabled: Boolean(activeEnvId) },
  );

  return (
    <PageCard>
      <Tabs
        activeKey={space}
        onChange={setSpace}
        items={[
          { key: "platform", label: "平台空间" },
          { key: "delivery", label: "交付空间" },
        ]}
      />
      <Toolbar
        updatedAt={q.updatedAt}
        onRefresh={q.refetch}
        right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>新建字典项</Button>}
      />
      {space === "platform" ? (
        <div style={{ padding: "0 24px 12px" }}>
          <Alert tone="info">高危脚本规则在平台空间（分类 script_risk_patterns）维护，修改会影响全部模板和命令执行的保存校验。</Alert>
        </div>
      ) : null}
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无字典项"
        columns={[
          { key: "category", title: "分类", render: (r) => <Tag>{r.category || r.typeCode || "default"}</Tag> },
          { key: "code", title: "编码", mono: true },
          { key: "content", title: "内容", render: (r) => r.content || r.value || "—" },
          { key: "description", title: "说明" },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(envPath(activeEnvId, `/dictionaries/${encodeURIComponent(r.id)}`));
                  q.refetch();
                  toast.success("已删除字典项");
                } catch (err) { toast.error(err.message); }
              }}>删除</Button>
            ),
          },
        ]}
      />
      <Modal open={open} title={`新建字典项（${space === "platform" ? "平台空间" : "交付空间"}）`} onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/dictionaries"), { ...form, namespace: space });
          toast.success("字典项已保存");
          setOpen(false);
          q.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="分类" required><Input value={form.category} placeholder="script_risk_patterns" onChange={(e) => setForm({ ...form, category: e.target.value })} /></FormField>
        <FormField label="编码" required><Input value={form.code} onChange={(e) => setForm({ ...form, code: e.target.value })} /></FormField>
        <FormField label="内容" required><Input value={form.content} onChange={(e) => setForm({ ...form, content: e.target.value })} /></FormField>
        <FormField label="说明" optional><Input value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
