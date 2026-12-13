// 资产模型（DESIGN.md 7.10，P1）：管理资产类型模型与编码规则。
import { useMemo, useState } from "react";
import { Button, Form, Input } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { assetKeys, deleteModel, saveModel, useModels, type AssetModel, type AssetModelInput } from "../api";
import { isValidModelCode } from "../util";

const M = msg.assets.models;

export function ModelsPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const canWrite = perms.has("cmdb.asset:write");
  const confirm = useConfirm();
  const list = useListState();

  const [editing, setEditing] = useState<AssetModel | "new" | null>(null);
  const [form] = Form.useForm<AssetModelInput>();

  const query = useModels(env);

  const save = useAction((v: AssetModelInput) => saveModel(env, editing && editing !== "new" ? editing.id : undefined, v), {
    invalidate: [assetKeys.models(env)],
    success: M.saved,
    onSuccess: () => setEditing(null),
  });
  const del = useAction((id: string) => deleteModel(env, id), {
    invalidate: [assetKeys.models(env)],
    success: M.removed,
  });

  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => !k || r.name.toLowerCase().includes(k) || r.code.toLowerCase().includes(k));
  }, [query.data, list.q]);

  const openNew = () => {
    form.resetFields();
    form.setFieldsValue({ name: "", code: "", groupName: "", description: "" });
    setEditing("new");
  };

  const openEdit = (r: AssetModel) => {
    form.setFieldsValue({
      name: r.name,
      code: r.code,
      groupName: r.groupName ?? "",
      description: r.description ?? "",
    });
    setEditing(r);
  };

  const submit = async () => {
    const v = await form.validateFields();
    await save.mutateAsync({
      name: v.name.trim(),
      code: v.code.trim(),
      groupName: (v.groupName ?? "").trim(),
      description: (v.description ?? "").trim(),
    });
  };

  const cols: Column<AssetModel>[] = [
    { key: "name", title: M.cols.name, dataIndex: "name", ellipsis: true },
    { key: "code", title: M.cols.code, width: 180, render: (_, r) => <Mono>{r.code}</Mono> },
    { key: "grp", title: M.cols.group, width: 140, render: (_, r) => r.groupName || msg.common.empty },
    { key: "desc", title: M.cols.description, dataIndex: "description", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
    { key: "upd", title: M.cols.updated, width: TIME_WIDTH, keepWidth: true, render: (_, r) => (r.updatedAt ? <Time value={r.updatedAt} /> : msg.common.empty) },
    {
      key: "ops",
      title: M.cols.actions,
      width: 140,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && { key: "edit", label: M.edit, onClick: () => openEdit(r) },
            canWrite && {
              key: "del",
              label: M.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: M.removeTitle(r.name),
                  content: M.removeBody,
                  okText: M.remove,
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
        search={{ value: list.q, onChange: list.setQ, placeholder: M.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={canWrite ? <Button type="primary" icon={<Plus size={15} />} onClick={openNew}>{M.add}</Button> : undefined}
      />
      <DataTable<AssetModel>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.q.trim() ? { title: M.noMatch } : { title: M.empty, description: M.emptyDesc }}
      />

      <FormDrawer
        open={editing !== null}
        title={editing === "new" ? M.addTitle : M.editTitle}
        size={480}
        submitting={save.isPending}
        onClose={() => setEditing(null)}
        onSubmit={() => void submit()}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={M.name} rules={[{ required: true, message: M.required(M.name) }]}>
            <Input />
          </Form.Item>
          <Form.Item
            name="code"
            label={M.code}
            extra={M.codeHelp}
            rules={[
              { required: true, message: M.required(M.code) },
              {
                validator: (_, val: string) => (!val || isValidModelCode(val) ? Promise.resolve() : Promise.reject(new Error(M.invalidCode))),
              },
            ]}
          >
            <Input disabled={editing !== "new"} />
          </Form.Item>
          <Form.Item name="groupName" label={M.group}>
            <Input />
          </Form.Item>
          <Form.Item name="description" label={M.description}>
            <Input.TextArea rows={3} />
          </Form.Item>
        </Form>
      </FormDrawer>
    </Card>
  );
}
