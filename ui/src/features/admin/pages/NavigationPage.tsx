// 菜单管理（DESIGN.md 7.10，P1）：仅调整显示名称（<=4 字）、启用状态与同级顺序，不含权限/可见性设置（ISS-18）。
import { useEffect, useMemo, useState } from "react";
import { Button, Input, Switch } from "antd";
import { ArrowDown, ArrowUp } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { IconButton } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import { Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { errorText, useAction } from "@/lib/query/action";
import { adminApi, adminKeys, useSystemMenus, type SystemMenuSetting } from "../api";
import s from "../admin.module.css";

const N = msg.admin.nav;

interface MenuTreeRow extends SystemMenuSetting {
  children?: MenuTreeRow[];
}

export function NavigationPage() {
  const menus = useSystemMenus();
  const [draft, setDraft] = useState<SystemMenuSetting[]>([]);
  const [dirty, setDirty] = useState(false);

  useEffect(() => {
    if (!menus.data?.items) return;
    setDraft(menus.data.items.map((x) => ({ ...x })));
    setDirty(false);
  }, [menus.data]);

  const invalidName = useMemo(
    () => draft.some((it) => Array.from(it.displayName.trim()).length > 4),
    [draft],
  );

  const treeRows = useMemo(() => {
    const byParent = new Map<string, SystemMenuSetting[]>();
    for (const item of draft) {
      const p = item.parentKey || "";
      const arr = byParent.get(p) ?? [];
      arr.push(item);
      byParent.set(p, arr);
    }
    const sortByOrder = (arr: SystemMenuSetting[]) =>
      [...arr].sort((a, b) => a.showOrder - b.showOrder || a.key.localeCompare(b.key));
    const roots = sortByOrder(byParent.get("") ?? []);
    return roots.map<MenuTreeRow>((root) => {
      const kids = sortByOrder(byParent.get(root.key) ?? []);
      return kids.length > 0 ? { ...root, children: kids } : { ...root };
    });
  }, [draft]);

  const updateItem = (key: string, patch: Partial<SystemMenuSetting>) => {
    setDraft((prev) => prev.map((it) => (it.key === key ? { ...it, ...patch } : it)));
    setDirty(true);
  };

  const moveSibling = (item: SystemMenuSetting, delta: -1 | 1) => {
    setDraft((prev) => {
      const parent = item.parentKey || "";
      const siblings = prev
        .filter((x) => (x.parentKey || "") === parent)
        .sort((a, b) => a.showOrder - b.showOrder || a.key.localeCompare(b.key));
      const idx = siblings.findIndex((x) => x.key === item.key);
      const nextIdx = idx + delta;
      if (idx < 0 || nextIdx < 0 || nextIdx >= siblings.length) return prev;
      const swapped = [...siblings];
      [swapped[idx], swapped[nextIdx]] = [swapped[nextIdx], swapped[idx]];
      const orderMap = new Map<string, number>();
      swapped.forEach((x, i) => orderMap.set(x.key, (i + 1) * 10));
      return prev.map((x) => (orderMap.has(x.key) ? { ...x, showOrder: orderMap.get(x.key)! } : x));
    });
    setDirty(true);
  };

  const restoreDefaults = () => {
    setDraft((prev) =>
      prev.map((it, i) => ({
        ...it,
        displayName: it.defaultName,
        enabled: true,
        showOrder: (i + 1) * 10,
      })),
    );
    setDirty(true);
  };

  const save = useAction(
    () =>
      adminApi.saveSystemMenus(
        draft.map((it) => ({
          key: it.key,
          displayName: it.displayName.trim() || it.defaultName,
          enabled: it.enabled,
          showOrder: it.showOrder,
        })),
      ),
    {
      invalidate: [adminKeys.menus, ["auth", "navigation"]],
      success: N.saved,
      errorToast: false,
      onSuccess: () => setDirty(false),
    },
  );

  const columns: Column<MenuTreeRow>[] = [
    { key: "defaultName", title: N.cols.defaultName, width: 176, render: (_, r) => <span className={s.strong}>{r.defaultName}</span> },
    {
      key: "displayName",
      title: N.cols.displayName,
      width: 200,
      render: (_, r) => {
        const over = Array.from(r.displayName.trim()).length > 4;
        return (
          <Input
            size="small"
            value={r.displayName}
            status={over ? "error" : undefined}
            maxLength={8}
            onChange={(e) => updateItem(r.key, { displayName: e.target.value })}
          />
        );
      },
    },
    {
      key: "scope",
      title: N.cols.scope,
      width: 108,
      render: (_, r) => <Tag outline>{N.scopes[r.scope] ?? r.scope}</Tag>,
    },
    { key: "path", title: N.cols.path, render: (_, r) => <Mono>{r.path}</Mono> },
    {
      key: "enabled",
      title: N.cols.enabled,
      width: 96,
      render: (_, r) => (
        <Switch size="small" checked={r.enabled} onChange={(checked) => updateItem(r.key, { enabled: checked })} />
      ),
    },
    {
      key: "order",
      title: N.cols.order,
      width: 112,
      render: (_, r) => (
        <div className={s.orderBtns}>
          <IconButton size="sm" label={N.moveUp} icon={<ArrowUp size={14} aria-hidden />} onClick={() => moveSibling(r, -1)} />
          <IconButton size="sm" label={N.moveDown} icon={<ArrowDown size={14} aria-hidden />} onClick={() => moveSibling(r, 1)} />
        </div>
      ),
    },
  ];

  return (
    <PageCard>
      <Toolbar
        updatedAt={menus.dataUpdatedAt || undefined}
        onRefresh={() => void menus.refetch()}
        refreshing={menus.isFetching}
        actions={
          <>
            {dirty && <span className={s.muted}>{N.unsaved}</span>}
            <Button onClick={restoreDefaults}>{N.restore}</Button>
            <Button type="primary" disabled={!dirty || invalidName} loading={save.isPending} onClick={() => save.mutate()}>
              {N.save}
            </Button>
          </>
        }
      />
      <div className={s.noticePad}>
        <Notice type={invalidName ? "error" : "info"}>{invalidName ? N.nameTooLong : N.desc}</Notice>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
      </div>
      <DataTable<MenuTreeRow>
        inset
        noFoot
        rowKey={(r) => r.key}
        columns={columns}
        data={treeRows}
        query={menus}
        empty={{ title: N.title }}
        expandable={{ defaultExpandAllRows: true }}
      />
    </PageCard>
  );
}
