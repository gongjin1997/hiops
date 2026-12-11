// 系统管理 › 环境管理列表（P6-15，DESIGN.md 7.7 / 13-drawer.png）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  Drawer,
  EnvTag,
  FormField,
  Input,
  OptionCards,
  PageCard,
  Toolbar,
  useToast,
} from "../../components";
import { api } from "../../lib/request/client";
import { useQuery } from "../../lib/query";
import { Link } from "../../lib/router";
import { normalizeList } from "../../lib/format";

export default function EnvironmentsPage() {
  const toast = useToast();
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [form, setForm] = useState({ name: "", class: "development", description: "" });
  const [busy, setBusy] = useState(false);

  const q = useQuery(["sys-environments"], () => api.get("/system/environments"));

  async function createEnv() {
    if (!form.name.trim()) {
      toast.warning("请填写环境名称");
      return;
    }
    setBusy(true);
    try {
      await api.post("/system/environments", {
        name: form.name.trim(),
        class: form.class,
        description: form.description.trim(),
      });
      toast.success("环境已创建并初始化独立业务 Schema");
      setDrawerOpen(false);
      setForm({ name: "", class: "development", description: "" });
      q.refetch();
    } catch (err) {
      toast.error(err.message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <PageCard>
      <Toolbar
        updatedAt={q.updatedAt}
        onRefresh={q.refetch}
        right={<Button variant="primary" icon="plus" onClick={() => setDrawerOpen(true)}>新建环境</Button>}
      />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无环境"
        columns={[
          {
            key: "name",
            title: "环境名称",
            render: (r) => (
              <Link to={`/console/admin/environments/${encodeURIComponent(r.id)}/members`} className="name">
                {r.name || r.id}
              </Link>
            ),
          },
          { key: "id", title: "环境标识", mono: true },
          { key: "class", title: "类型", render: (r) => <EnvTag envClass={r.class || "custom"} /> },
          { key: "description", title: "说明" },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <div className="actions">
                <Link to={`/console/admin/environments/${encodeURIComponent(r.id)}/basic`} className="btn link">基本信息</Link>
                <Link to={`/console/admin/environments/${encodeURIComponent(r.id)}/members`} className="btn link">成员与权限</Link>
                <Link to={`/console/admin/environments/${encodeURIComponent(r.id)}/integrations`} className="btn link">连接配置</Link>
              </div>
            ),
          },
        ]}
      />
      <Drawer
        open={drawerOpen}
        title="新建环境"
        busy={busy}
        onClose={() => setDrawerOpen(false)}
        footer={<><Button onClick={() => setDrawerOpen(false)} disabled={busy}>取消</Button><Button variant="primary" loading={busy} onClick={createEnv}>创建环境</Button></>}
      >
        <FormField label="环境名称" required><Input value={form.name} placeholder="例如：华东生产" onChange={(e) => setForm({ ...form, name: e.target.value })} /></FormField>
        <FormField label="环境类型" required>
          <OptionCards
            columns={2}
            value={form.class}
            onChange={(v) => setForm({ ...form, class: v })}
            options={[
              { value: "production", label: "生产", desc: "页头常驻红色警告底线，默认开启受保护目标保护" },
              { value: "staging", label: "预发布", desc: "用于上线前集成验收与灰度演练" },
              { value: "development", label: "开发", desc: "研发联调与功能验证环境" },
              { value: "custom", label: "自定义", desc: "专用测试或隔离环境" },
            ]}
          />
        </FormField>
        <FormField label="说明" optional><Input value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} /></FormField>
      </Drawer>
    </PageCard>
  );
}
