// 动态分组（DESIGN.md 7.10，P1）：按规则自动圈定主机并实时预览命中前 20 台。
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { Button, Form, Input, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { EmptyState } from "@/components/States/States";
import { Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { DefinitionDrawer, hostList, useDefinitionForm, useDefinitionWrite } from "../definitionForm";
import L from "../definitionMessages.json";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import {
  assetKeys,
  deleteDynamicGroup,
  saveDynamicGroup,
  useDynamicGroups,
  useHosts,
  type Host,
  type DynamicGroup,
  type DynamicGroupInput,
} from "../api";
import s from "../assets.module.css";

const G = msg.assets.groups;

type MatchField = keyof typeof L.labels;
const aliases = new Map<string, MatchField>([
  ["host_name", "hostName"], ["host_innerip", "address"], ["region_code", "regionCode"],
  ["region_name", "regionName"], ["group_name", "securityZoneName"], ["business_group", "businessGroup"],
  ["topology_node", "topologyNode"], ["lifecycle_status", "lifecycleStatus"],
]);

function matchField(value?: string): MatchField | undefined {
  const key = value?.trim() || "hostName";
  return Object.hasOwn(L.labels, key) ? key as MatchField : aliases.get(key);
}

function fieldLabel(value?: string) {
  const field = matchField(value);
  return field ? L.labels[field] : L.unknownField;
}

export function GroupsPage() {
  const env = useRequiredEnvId();
  const canWrite = useDefinitionWrite(env, "groups");
  return <ConfirmProvider key={JSON.stringify([env, canWrite])}>
    <GroupList env={env} canWrite={canWrite} />
  </ConfirmProvider>;
}

function GroupList({ env, canWrite }: { env: string; canWrite: boolean }) {
  const confirm = useConfirm();
  const list = useListState();

  const [editing, setEditing] = useState<DynamicGroup | "new" | null>(null);
  const [viewing, setViewing] = useState<DynamicGroup | null>(null);

  const query = useDynamicGroups(env);
  const hosts = useHosts(env);
  const matched = hostList(viewing?.matchedHosts);

  const hostByName = useMemo(() => {
    const m = new Map<string, string>();
    for (const h of hosts.data ?? []) {
      m.set(h.hostName, h.id);
    }
    return m;
  }, [hosts.data]);

  const del = useAction((id: string) => deleteDynamicGroup(env, id), {
    invalidate: [assetKeys.groups(env)],
    success: G.removed,
  });

  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => !k || r.name.toLowerCase().includes(k) || (r.matchPattern ?? "").toLowerCase().includes(k));
  }, [query.data, list.q]);

  const cols: Column<DynamicGroup>[] = [
    { key: "name", title: G.cols.name, dataIndex: "name", ellipsis: true },
    {
      key: "cond",
      title: G.cols.condition,
      render: (_, r) =>
        r.matchPattern ? G.condition(fieldLabel(r.matchField), r.matchPattern) : G.conditionAll,
    },
    { key: "cnt", title: G.cols.matched, width: 120, align: "right", render: (_, r) => G.matched(hostList(r.matchedHosts).length) },
    { key: "desc", title: G.cols.description, dataIndex: "description", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
    {
      key: "ops",
      title: G.cols.actions,
      width: 210,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "view", label: G.viewHosts, onClick: () => setViewing(r) },
            canWrite && { key: "edit", label: G.edit, onClick: () => setEditing(r) },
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
        actions={canWrite ? <Button type="primary" icon={<Plus size={15} />} onClick={() => setEditing("new")}>{G.add}</Button> : undefined}
      />
      <DataTable<DynamicGroup>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.q.trim() ? { title: G.noMatch } : { title: G.empty, description: G.emptyDesc }}
      />

      {canWrite && editing && <GroupEditor env={env} record={editing === "new" ? undefined : editing}
        hosts={hosts.data ?? []} close={() => setEditing(null)} />}

      {viewing && <DefinitionDrawer
        open
        title={G.hostsTitle(viewing.name)}
        size={480}
        readOnly
        onClose={() => setViewing(null)}
        onSubmit={() => setViewing(null)}
      >
        {matched.length === 0 ? (
          <EmptyState title={G.previewEmpty} />
        ) : (
          <div className={s.chips}>
            {matched.map((name, index) => {
              const id = hostByName.get(name);
              return (
                <Tag key={index}>
                  {id ? <Link to={envHref(env, `assets/hosts/${encodeURIComponent(id)}`)}><Mono>{name}</Mono></Link> : <Mono>{name}</Mono>}
                </Tag>
              );
            })}
          </div>
        )}
      </DefinitionDrawer>}
    </Card>
  );
}

function GroupEditor({ env, record, hosts, close }: {
  env: string; record?: DynamicGroup; hosts: Host[]; close: () => void;
}) {
  const initial: DynamicGroupInput = {
    name: record?.name ?? "", matchField: record?.matchField?.trim() || "hostName",
    matchPattern: record?.matchPattern ?? "", description: record?.description ?? "",
  };
  const editor = useDefinitionForm<DynamicGroupInput>(env, "groups", record?.id, v => saveDynamicGroup(env, record?.id, {
    name: v.name.trim(), matchField: v.matchField || "hostName",
    matchPattern: v.matchPattern.trim(), description: v.description.trim(),
  }), close);
  const field = matchField(Form.useWatch("matchField", editor.formProps.form) ?? initial.matchField);
  const pattern = Form.useWatch("matchPattern", editor.formProps.form) ?? initial.matchPattern;
  const previewHosts = useMemo(() => {
    const p = pattern.trim().toLowerCase();
    const matched = hosts.filter(h => field && h.lifecycleStatus !== "retired" &&
      (!p || (h[field] ?? "").toLowerCase().includes(p)));
    return { total: matched.length, top: matched.slice(0, 20) };
  }, [hosts, field, pattern]);

  return (
    <DefinitionDrawer {...editor.drawer} title={record ? G.editTitle : G.addTitle} size={480}>
      <Form {...editor.formProps} layout="vertical" initialValues={initial}>
        <Form.Item name="name" label={G.name} validateTrigger="onBlur"
          rules={[{ required: true, whitespace: true, message: L.requiredGroup }]}>
          <Input />
        </Form.Item>
        <Form.Item name="matchField" label={G.field}>
          <Select options={Object.entries(L.labels).map(([value, label]) => ({ value, label }))}
            labelRender={({ value }) => fieldLabel(String(value))} />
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
    </DefinitionDrawer>
  );
}
