// 动态分组（DESIGN.md 7.10，P1）：按规则自动圈定主机并实时预览命中前 20 台。
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { Button, Form, Input, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import {
  assetKeys,
  deleteDynamicGroup,
  saveDynamicGroup,
  useDynamicGroups,
  useHosts,
  type DynamicGroup,
  type DynamicGroupInput,
} from "../api";
import s from "../assets.module.css";

const G = msg.assets.groups;

export function GroupsPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const canWrite = perms.has("cmdb.asset:write");
  const confirm = useConfirm();
  const list = useListState();

  const [editing, setEditing] = useState<DynamicGroup | "new" | null>(null);
  const [viewing, setViewing] = useState<DynamicGroup | null>(null);
  const [form] = Form.useForm<DynamicGroupInput>();

  const query = useDynamicGroups(env);
  const hosts = useHosts(env);
  const watchPattern = Form.useWatch("matchPattern", form) ?? "";

  const hostByName = useMemo(() => {
    const m = new Map<string, string>();
    for (const h of hosts.data ?? []) {
      m.set(h.hostName, h.id);
    }
    return m;
  }, [hosts.data]);

  const previewHosts = useMemo(() => {
    const p = watchPattern.trim().toLowerCase();
    const matched = (hosts.data ?? []).filter((h) => h.lifecycleStatus !== "retired" && (!p || h.hostName.toLowerCase().includes(p)));
    return { total: matched.length, top: matched.slice(0, 20) };
  }, [hosts.data, watchPattern]);

  const save = useAction((v: DynamicGroupInput) => saveDynamicGroup(env, editing && editing !== "new" ? editing.id : undefined, v), {
    invalidate: [assetKeys.groups(env)],
    success: G.saved,
    onSuccess: () => setEditing(null),
  });
  const del = useAction((id: string) => deleteDynamicGroup(env, id), {
    invalidate: [assetKeys.groups(env)],
    success: G.removed,
  });

  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => !k || r.name.toLowerCase().includes(k) || (r.matchPattern ?? "").toLowerCase().includes(k));
  }, [query.data, list.q]);

  const openNew = () => {
    form.resetFields();
    form.setFieldsValue({ name: "", matchField: "hostName", matchPattern: "", description: "" });
    setEditing("new");
  };

  const openEdit = (r: DynamicGroup) => {
    form.setFieldsValue({
      name: r.name,
      matchField: r.matchField || "hostName",
      matchPattern: r.matchPattern ?? "",
      description: r.description ?? "",
    });
    setEditing(r);
  };

  const submit = async () => {
    const v = await form.validateFields();
    await save.mutateAsync({
      name: v.name.trim(),
      matchField: v.matchField || "hostName",
      matchPattern: (v.matchPattern ?? "").trim(),
      description: (v.description ?? "").trim(),
    });
  };

  const cols: Column<DynamicGroup>[] = [
    { key: "name", title: G.cols.name, dataIndex: "name", ellipsis: true },
    {
      key: "cond",
      title: G.cols.condition,
      render: (_, r) =>
        r.matchPattern ? G.condition(G.fields[r.matchField || "hostName"] ?? r.matchField ?? "", r.matchPattern) : G.conditionAll,
    },
    { key: "cnt", title: G.cols.matched, width: 120, align: "right", render: (_, r) => G.matched((r.matchedHosts ?? []).length) },
    { key: "desc", title: G.cols.description, dataIndex: "description", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
    {
      key: "ops",
      title: G.cols.actions,
      width: 210,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "view", label: G.viewHosts, onClick: () => setViewing(r) },
            canWrite && { key: "edit", label: G.edit, onClick: () => openEdit(r) },
            canWrite && {
              key: "del",
              label: G.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: G.removeTitle(r.name),
                  content: G.removeBody,
                  okText: G.remove,
                  danger: true,
                  onOk: () => del.mutateAsync(r.id),
                }),
            },
          ]}
        />
      ),
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: G.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={canWrite ? <Button type="primary" icon={<Plus size={15} />} onClick={openNew}>{G.add}</Button> : undefined}
      />
      <DataTable<DynamicGroup>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.q.trim() ? { title: G.noMatch } : { title: G.empty, description: G.emptyDesc }}
      />

      <FormDrawer
        open={editing !== null}
        title={editing === "new" ? G.addTitle : G.editTitle}
        size={480}
        submitting={save.isPending}
        onClose={() => setEditing(null)}
        onSubmit={() => void submit()}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={G.name} rules={[{ required: true, message: msg.assets.models.required(G.name) }]}>
            <Input />
          </Form.Item>
          <Form.Item name="matchField" label={G.field}>
            <Select options={Object.entries(G.fields).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
          <Form.Item name="matchPattern" label={`${G.op} · ${G.pattern}`} extra={G.patternHelp}>
            <Input />
          </Form.Item>
          <Form.Item name="description" label={G.description}>
            <Input.TextArea rows={2} />
          </Form.Item>
        </Form>

        <div className={s.previewBox}>
          <div className={s.sectionHead}>
            <span className={s.strong}>{G.preview}</span>
            <span className={s.muted}>
              {G.previewCount(previewHosts.total)} · {G.previewTop}
            </span>
          </div>
          {previewHosts.top.length === 0 ? (
            <span className={s.muted}>{G.previewEmpty}</span>
          ) : (
            <div className={s.chips}>
              {previewHosts.top.map((h) => (
                <Tag key={h.id}>
                  <Mono>{h.hostName}</Mono>
                </Tag>
              ))}
            </div>
          )}
          <span className={s.muted}>{G.previewNote}</span>
        </div>
      </FormDrawer>

      <FormDrawer
        open={viewing !== null}
        title={viewing ? G.hostsTitle(viewing.name) : ""}
        size={480}
        readOnly
        onClose={() => setViewing(null)}
        onSubmit={() => setViewing(null)}
      >
        {(viewing?.matchedHosts ?? []).length === 0 ? (
          <EmptyState title={G.previewEmpty} />
        ) : (
          <div className={s.chips}>
            {(viewing?.matchedHosts ?? []).map((name) => {
              const id = hostByName.get(name);
              return (
                <Tag key={name}>
                  {id ? <Link to={envHref(env, `assets/hosts/${encodeURIComponent(id)}`)}><Mono>{name}</Mono></Link> : <Mono>{name}</Mono>}
                </Tag>
              );
            })}
          </div>
        )}
      </FormDrawer>
    </Card>
  );
}
