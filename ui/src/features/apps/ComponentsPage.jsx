// 组件模板（P6-08，DESIGN.md 7.4：YAML/JSON 可复用部署内容片段）。
import React, { useState } from "react";
import {
  Button,
  CodeEditor,
  ConfirmDanger,
  DataTable,
  Drawer,
  FormField,
  Input,
  PageCard,
  Segmented,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function ComponentsPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [delTarget, setDelTarget] = useState(null);
  const [form, setForm] = useState({ name: "", code: "", format: "yaml", content: "", description: "" });

  const compQ = useQuery(
    ["deploy-components", activeEnvId],
    () => api.get(envPath(activeEnvId, "/deploy/components")),
    { enabled: Boolean(activeEnvId) },
  );

  async function saveComp() {
    if (!form.name.trim() || !form.code.trim()) {
      toast.warning("请填写组件名称和编码");
      return;
    }
    try {
      await api.post(envPath(activeEnvId, "/deploy/components"), form);
      toast.success("组件模板已保存");
      setDrawerOpen(false);
      setForm({ name: "", code: "", format: "yaml", content: "", description: "" });
      compQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Toolbar
        updatedAt={compQ.updatedAt}
        onRefresh={compQ.refetch}
        right={<Button variant="primary" icon="plus" onClick={() => setDrawerOpen(true)}>新建组件模板</Button>}
      />
      <DataTable
        loading={compQ.loading}
        error={compQ.error}
        onRetry={compQ.refetch}
        rows={normalizeList(compQ.data)}
        emptyTitle="暂无组件模板"
        columns={[
          { key: "name", title: "组件名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "code", title: "编码", mono: true },
          { key: "format", title: "格式", render: (r) => <Tag>{(r.format || "yaml").toUpperCase()}</Tag> },
          { key: "description", title: "描述" },
          { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
          { key: "actions", title: "操作", render: (r) => <Button variant="link" className="danger-text" onClick={() => setDelTarget(r)}>删除</Button> },
        ]}
      />

      <Drawer
        open={drawerOpen}
        title="新建组件模板"
        onClose={() => setDrawerOpen(false)}
        footer={<><Button onClick={() => setDrawerOpen(false)}>取消</Button><Button variant="primary" onClick={saveComp}>保存</Button></>}
      >
        <FormField label="组件名称" required><Input maxLength={64} value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="组件编码" required><Input maxLength={64} value={form.code} onChange={(e) => setForm({ ...form, code: e.target.value })} /></FormField>
        <FormField label="内容格式">
          <Segmented value={form.format} onChange={(v) => setForm({ ...form, format: v })} options={[{ value: "yaml", label: "YAML" }, { value: "json", label: "JSON" }]} />
        </FormField>
        <FormField label="内容（上限 5000 字符）" required>
          <CodeEditor language={form.format} value={form.content} onChange={(v) => setForm({ ...form, content: v })} />
        </FormField>
      </Drawer>

      <ConfirmDanger
        open={Boolean(delTarget)}
        title={`删除组件模板“${delTarget?.name || ""}”`}
        description="删除后不可恢复。"
        onClose={() => setDelTarget(null)}
        onConfirm={async () => {
          try {
            await api.del(envPath(activeEnvId, `/deploy/components/${encodeURIComponent(delTarget.id)}`));
            setDelTarget(null);
            compQ.refetch();
            toast.success("已删除组件模板");
          } catch (err) { toast.error(err.message); }
        }}
      />
    </PageCard>
  );
}
