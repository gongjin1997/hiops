// 基础数据（DESIGN.md 7.10，P1）：企业 › 区域 › 安全域的树形表格，是这三级数据的唯一来源，主机和区域规则直接引用。
// 行操作：新增子数据、复制、编辑、删除（有子节点时不能删，旁边说明子节点数）。
import { useEffect, useMemo, useState } from "react";
import { Button, Form, Input, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { Tag } from "@/components/Status/Status";
import { FormModal } from "@/components/Overlay/Forms";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import { configKeys, masterDataApi, useMasterData, type MasterDataInput, type MasterDataNode } from "../api";
import { compact, useDeleteConfirm, useEnvAccess } from "../util";
import s from "../config.module.css";

const M = msg.config.masterData;
const LEVELS = ["enterprise", "region", "security_domain"] as const;

/** 历史数据的类型写法不统一（tenant、security_area……），归一到三级。 */
function levelOf(t: string): (typeof LEVELS)[number] | "" {
  const v = t.toLowerCase();
  if (v === "enterprise" || v === "tenant" || v === "company") return "enterprise";
  if (v === "region") return "region";
  if (v === "security_domain" || v === "security_area" || v === "security_zone") return "security_domain";
  return "";
}
const typeLabel = (t: string) => M.types[levelOf(t)] ?? t;
const childLevel = (t: string) => {
  const i = LEVELS.indexOf(levelOf(t) as (typeof LEVELS)[number]);
  return i >= 0 && i < LEVELS.length - 1 ? LEVELS[i + 1] : undefined;
};

interface Row extends MasterDataNode {
  children?: Row[];
}

type Editing = { mode: "new" | "edit" | "child" | "copy"; node?: MasterDataNode; parent?: MasterDataNode };

export function MasterDataPage() {
  const { env, can } = useEnvAccess();
  const list = useListState({ filterKeys: ["type"] });
  const data = useMasterData(env);
  const [editing, setEditing] = useState<Editing | null>(null);
  const confirmDelete = useDeleteConfirm();
  const remove = useAction((id: string) => masterDataApi.remove(env, id), { success: M.deleted, invalidate: [configKeys.masterData(env)], errorToast: false });
  const canWrite = can("config.masterdata:write");

  const nodes = useMemo(() => data.data?.items ?? [], [data.data]);
  const childCount = useMemo(() => {
    const m = new Map<string, number>();
    for (const n of nodes) if (n.parentId) m.set(n.parentId, (m.get(n.parentId) ?? 0) + 1);
    return m;
  }, [nodes]);

  // 关键字和层级筛选：命中的节点连同它的上级一起保留
  const tree = useMemo(() => {
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const kw = list.q.toLowerCase();
    const type = list.filters.type;
    const hit = (n: MasterDataNode) =>
      (!kw || n.sourceName.toLowerCase().includes(kw) || (n.code ?? "").toLowerCase().includes(kw)) && (!type || levelOf(n.sourceType) === type);
    const keep = new Set<string>();
    for (const n of nodes) {
      if (!hit(n)) continue;
      let cur: MasterDataNode | undefined = n;
      while (cur && !keep.has(cur.id)) {
        keep.add(cur.id);
        cur = cur.parentId ? byId.get(cur.parentId) : undefined;
      }
    }
    const rows = new Map<string, Row>();
    for (const n of nodes) if (keep.has(n.id)) rows.set(n.id, { ...n });
    const roots: Row[] = [];
    for (const r of rows.values()) {
      const parent = r.parentId ? rows.get(r.parentId) : undefined;
      if (parent) (parent.children ??= []).push(r);
      else roots.push(r);
    }
    const sort = (xs: Row[]) => {
      xs.sort((a, b) => a.sourceName.localeCompare(b.sourceName, "zh-CN"));
      for (const x of xs) if (x.children) sort(x.children);
    };
    sort(roots);
    return roots;
  }, [nodes, list.q, list.filters.type]);

  const [expanded, setExpanded] = useState<string[]>([]);
  useEffect(() => {
    // 数据到达或筛选变化时全部展开（层级只有三级）
    setExpanded(nodes.filter((n) => childCount.has(n.id)).map((n) => n.id));
  }, [nodes, childCount, list.q, list.filters.type]);

  const columns = compact<Column<Row>>([
    { key: "name", title: M.cols.name, render: (_, r) => <span className={s.strong}>{r.sourceName}</span> },
    { key: "type", title: M.cols.type, width: 120, render: (_, r) => <Tag outline>{typeLabel(r.sourceType)}</Tag> },
    { key: "code", title: M.cols.code, render: (_, r) => (r.code ? <Mono>{r.code}</Mono> : msg.common.empty) },
    { key: "description", title: M.cols.description, render: (_, r) => r.description || msg.common.empty },
    canWrite && {
      key: "ops", title: M.cols.actions, width: 220,
      render: (_, r) => {
        const next = childLevel(r.sourceType);
        const kids = childCount.get(r.id) ?? 0;
        return (
          <RowActions
            actions={[
              next && { key: "child", label: M.addChild, onClick: () => setEditing({ mode: "child", parent: r }) },
              { key: "edit", label: M.edit, onClick: () => setEditing({ mode: "edit", node: r }) },
              { key: "copy", label: M.copy, onClick: () => setEditing({ mode: "copy", node: r }) },
              {
                key: "delete", label: M.delete, danger: true, disabled: kids > 0, disabledReason: M.deleteChildren(kids),
                onClick: () => void confirmDelete({ title: M.deleteTitle(r.sourceName), content: M.deleteBody, name: r.sourceName, okText: M.delete, onOk: () => remove.mutateAsync(r.id) }),
              },
            ]}
          />
        );
      },
    },
  ]);

  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: M.search }}
        filters={[{
          key: "type", label: M.type, value: list.filters.type, onChange: (v) => list.setFilter("type", v),
          options: LEVELS.map((l) => ({ value: l, label: M.types[l] })),
        }]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={data.dataUpdatedAt}
        onRefresh={() => void data.refetch()}
        refreshing={data.isFetching}
        actions={canWrite && <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setEditing({ mode: "new" })}>{M.create}</Button>}
      />
      <DataTable<Row>
        columns={columns}
        rowKey={(r) => r.id}
        data={data.data ? tree : undefined}
        query={data}
        total={nodes.length}
        expandable={{ expandedRowKeys: expanded, onExpandedRowsChange: (keys) => setExpanded(keys as string[]), indentSize: 20 }}
        empty={{ title: M.emptyTitle, description: M.emptyDesc, action: canWrite ? <Button type="primary" onClick={() => setEditing({ mode: "new" })}>{M.create}</Button> : undefined }}
        noMatch={list.filtered && { title: M.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav["config.masterdata"]}
      />
      {editing && <NodeModal env={env} editing={editing} nodes={nodes} onClose={() => setEditing(null)} />}
    </PageCard>
  );
}

interface FormValues {
  sourceType: string;
  sourceName: string;
  parentId?: string;
  code?: string;
  description?: string;
}

function NodeModal({ env, editing, nodes, onClose }: { env: string; editing: Editing; nodes: MasterDataNode[]; onClose: () => void }) {
  const [form] = Form.useForm<FormValues>();
  const [dirty, setDirty] = useState(false);
  const { mode, node, parent } = editing;
  const initial: FormValues = useMemo(() => {
    if (mode === "child" && parent) return { sourceType: childLevel(parent.sourceType) ?? "region", sourceName: "", parentId: parent.id };
    if (mode === "new") return { sourceType: "enterprise", sourceName: "" };
    const n = node as MasterDataNode;
    return {
      sourceType: levelOf(n.sourceType) || n.sourceType,
      sourceName: mode === "copy" ? `${n.sourceName}${M.copySuffix}` : n.sourceName,
      parentId: n.parentId || undefined,
      code: mode === "copy" ? "" : n.code,
      description: n.description,
    };
  }, [mode, node, parent]);
  const type = (Form.useWatch("sourceType", form) as string | undefined) ?? initial.sourceType;
  const parentLevel = LEVELS[LEVELS.indexOf(levelOf(type) as (typeof LEVELS)[number]) - 1];
  const parentOptions = parentLevel ? nodes.filter((n) => levelOf(n.sourceType) === parentLevel).map((n) => ({ value: n.id, label: n.sourceName })) : [];

  const save = useAction(
    (v: FormValues) => {
      const body: MasterDataInput = {
        sourceType: v.sourceType,
        sourceName: v.sourceName.trim(),
        parentId: v.parentId ?? "",
        code: (v.code ?? "").trim(),
        description: (v.description ?? "").trim(),
      };
      return mode === "edit" && node ? masterDataApi.update(env, node.id, body) : masterDataApi.create(env, body);
    },
    { success: M.saved, invalidate: [configKeys.masterData(env)], errorToast: false, onSuccess: onClose },
  );

  const title = mode === "edit" && node ? M.formEdit(node.sourceName)
    : mode === "child" && parent ? M.formChild(typeLabel(initial.sourceType), parent.sourceName)
    : M.formNew(typeLabel(initial.sourceType));

  return (
    <FormModal open title={title} onClose={onClose} onSubmit={() => form.submit()} submitting={save.isPending}
      error={save.error ? errorText(save.error) : undefined} dirty={dirty}>
      <Form form={form} layout="vertical" requiredMark initialValues={initial} onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item name="sourceType" label={M.cols.type} rules={[{ required: true }]}>
          <Select disabled={mode === "child" || mode === "edit"} options={LEVELS.map((l) => ({ value: l, label: M.types[l] }))} />
        </Form.Item>
        {parentLevel && (
          <Form.Item name="parentId" label={M.parent} rules={[{ required: true }]}>
            <Select disabled={mode === "child"} showSearch optionFilterProp="label" options={parentOptions} />
          </Form.Item>
        )}
        <Form.Item name="sourceName" label={M.name} rules={[{ required: true, whitespace: true, message: M.nameRequired }]}>
          <Input maxLength={128} autoFocus />
        </Form.Item>
        <Form.Item name="code" label={M.code}>
          <Input maxLength={64} spellCheck={false} />
        </Form.Item>
        <Form.Item name="description" label={M.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 5 }} maxLength={512} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
