// 全平台访问令牌与菜单管理（P6-15，DESIGN.md 7.10 & 7.17：菜单管理仅调整顺序、启用、显示名，不含可见性）。
import React, { useState } from "react";
import { Alert, Button, DataTable, Input, PageCard, Switch, Tag, Toolbar, useToast } from "../../components";
import { api } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export function TokensPage() {
  const toast = useToast();
  const q = useQuery(["sys-tokens"], () => api.get("/system/tokens"));

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无全平台访问令牌"
        columns={[
          { key: "name", title: "令牌名称", render: (r) => <span className="name">{r.name}</span> },
          { key: "ownerName", title: "所属主体", render: (r) => r.ownerName || r.ownerId || "—" },
          { key: "subjectType", title: "类型", render: (r) => <Tag>{r.subjectType || "personal_token"}</Tag> },
          { key: "expiresAt", title: "到期时间", num: true, render: (r) => formatTime(r.expiresAt) },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(`/system/tokens/${encodeURIComponent(r.id)}`);
                  q.refetch();
                  toast.success("已吊销令牌");
                } catch (err) { toast.error(err.message); }
              }}>吊销</Button>
            ),
          },
        ]}
      />
    </PageCard>
  );
}

export function MenusPage() {
  const { reloadNav } = useAuth();
  const toast = useToast();
  const q = useQuery(["sys-menus"], () => api.get("/system/menus"));
  const [edits, setEdits] = useState({});
  const [busy, setBusy] = useState(false);

  const items = normalizeList(q.data);

  async function saveMenus() {
    setBusy(true);
    try {
      const payload = items.map((m) => ({
        key: m.key,
        displayName: (edits[m.key]?.displayName ?? m.displayName ?? m.defaultName).trim(),
        enabled: edits[m.key]?.enabled ?? m.enabled,
        showOrder: Number(edits[m.key]?.showOrder ?? m.showOrder) || 10,
      }));
      await api.put("/system/menus", { items: payload });
      toast.success("菜单显示设置已保存并立即生效");
      setEdits({});
      q.refetch();
      reloadNav();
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
        right={<Button variant="primary" loading={busy} onClick={saveMenus}>保存菜单设置</Button>}
      />
      <div style={{ padding: "0 24px 12px" }}>
        <Alert tone="info">菜单可见性严格由用户有效权限计算；此处仅可调整启用状态、显示名称（四字以内）与排列顺序，不能新增任意外部地址。</Alert>
      </div>
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={items}
        rowKey="key"
        emptyTitle="暂无菜单项"
        columns={[
          { key: "key", title: "路由标识", mono: true },
          { key: "defaultName", title: "默认名称" },
          {
            key: "displayName",
            title: "显示名称",
            render: (r) => (
              <Input
                size="sm"
                maxLength={8}
                value={edits[r.key]?.displayName ?? r.displayName ?? r.defaultName}
                onChange={(e) => setEdits((p) => ({ ...p, [r.key]: { ...p[r.key], displayName: e.target.value } }))}
              />
            ),
          },
          {
            key: "showOrder",
            title: "顺序",
            width: 100,
            render: (r) => (
              <Input
                size="sm"
                type="number"
                value={edits[r.key]?.showOrder ?? r.showOrder ?? 10}
                onChange={(e) => setEdits((p) => ({ ...p, [r.key]: { ...p[r.key], showOrder: e.target.value } }))}
              />
            ),
          },
          {
            key: "enabled",
            title: "启用",
            render: (r) => (
              <Switch
                checked={edits[r.key]?.enabled ?? r.enabled ?? true}
                onChange={(v) => setEdits((p) => ({ ...p, [r.key]: { ...p[r.key], enabled: v } }))}
              />
            ),
          },
        ]}
      />
    </PageCard>
  );
}
