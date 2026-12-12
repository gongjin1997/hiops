// 环境管理列表（DESIGN.md 7.7，P1）：环境名称、类型、我的角色、参数来源、说明、操作（编辑、成员、设为默认环境）。
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { Button } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { StatusTag, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { ENV_CLASS_TONE, envKeys, normalizeEnvClass, selectSessionEnvironment } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { adminKeys, useSystemEnvironments, type SystemEnvironment } from "../api";
import { EnvEditDrawer } from "../sections/EnvEditDrawer";
import { normalizeEnvRole } from "../util";
import s from "../admin.module.css";

const E = msg.admin.env;
const C = msg.admin.common;

export function EnvironmentsPage() {
  const navigate = useNavigate();
  const perms = usePermissions(undefined);
  const canWrite = perms.has("system.environment:write");
  const list = useListState({ filterKeys: ["class"] });
  const envs = useSystemEnvironments();
  const [drawer, setDrawer] = useState<{ open: boolean; editing: SystemEnvironment | null }>({ open: false, editing: null });
  // 从环境切换面板的“新建环境”进来（?create=1）：直接打开新建抽屉
  const [sp, setSp] = useSearchParams();
  const wantCreate = sp.get("create") === "1";
  useEffect(() => {
    if (!wantCreate) return;
    if (canWrite) setDrawer({ open: true, editing: null });
    setSp((p) => { p.delete("create"); return p; }, { replace: true });
  }, [wantCreate, canWrite, setSp]);

  const setDefault = useAction((env: SystemEnvironment) => selectSessionEnvironment(env.id), {
    invalidate: [adminKeys.envs, envKeys.list],
    success: (_, env) => E.defaultSwitched(env.name),
  });

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase();
    const cls = list.filters.class;
    return (envs.data ?? []).filter((it) => {
      if (cls && it.class !== cls) return false;
      if (!kw) return true;
      return it.name.toLowerCase().includes(kw) || it.description.toLowerCase().includes(kw);
    });
  }, [envs.data, list.q, list.filters.class]);

  const columns: Column<SystemEnvironment>[] = [
    {
      key: "name",
      title: E.cols.name,
      render: (_, r) => (
        <div className={s.inlineRow}>
          <Link to={`/console/admin/environments/${enc(r.id)}/basic`} className={s.strong}>
            {r.name}
          </Link>
          {r.selected && <Tag>{E.currentDefault}</Tag>}
        </div>
      ),
    },
    {
      key: "class",
      title: E.cols.class,
      width: 112,
      render: (_, r) => {
        const cls = normalizeEnvClass(r.class);
        return (
          <StatusTag tone={ENV_CLASS_TONE[cls]} icon={false}>
            {E.classes[cls] ?? r.class}
          </StatusTag>
        );
      },
    },
    {
      key: "role",
      title: E.cols.myRole,
      width: 108,
      render: (_, r) => (r.role ? <Tag outline>{C.levels[normalizeEnvRole(r.role)] ?? r.role}</Tag> : msg.common.empty),
    },
    {
      key: "params",
      title: E.cols.paramMode,
      width: 148,
      render: (_, r) => (r.localDeploymentParameters ? E.paramLocal : E.paramTemplate),
    },
    {
      key: "desc",
      title: E.cols.description,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: "ops",
      title: E.cols.actions,
      width: 224,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && { key: "edit", label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) },
            { key: "members", label: E.membersAction, onClick: () => navigate(`/console/admin/environments/${enc(r.id)}/members`) },
            { key: "detail", label: C.detail, onClick: () => navigate(`/console/admin/environments/${enc(r.id)}/basic`) },
            !r.selected && r.role ? { key: "default", label: E.setDefault, onClick: () => setDefault.mutate(r) } : false,
          ]}
        />
      ),
    },
  ];

  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: E.search }}
        filters={[
          {
            key: "class",
            label: E.classFilter,
            value: list.filters.class,
            onChange: (v) => list.setFilter("class", v),
            options: Object.entries(E.classes).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={envs.dataUpdatedAt || undefined}
        onRefresh={() => void envs.refetch()}
        refreshing={envs.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({ open: true, editing: null })}>
              {E.create}
            </Button>
          )
        }
      />
      <DataTable<SystemEnvironment>
        inset
        rowKey={(r) => r.id}
        columns={columns}
        data={rows}
        query={envs}
        empty={
          list.filtered
            ? { title: E.noMatch, action: <Button size="small" onClick={list.reset}>{msg.common.reset}</Button> }
            : { title: E.emptyTitle, description: E.emptyDesc }
        }
      />
      <EnvEditDrawer
        open={drawer.open}
        editing={drawer.editing}
        onClose={() => setDrawer({ open: false, editing: null })}
      />
    </PageCard>
  );
}
