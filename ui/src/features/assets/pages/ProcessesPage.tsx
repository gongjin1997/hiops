// 进程管理（DESIGN.md 7.10，P1）：登记与主机关联的进程定义。
import { useMemo, useState } from "react";
import { Button, Form, Input, InputNumber } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { assetKeys, deleteProcess, saveProcess, useProcesses, type ProcessDef, type ProcessInput } from "../api";

const P = msg.assets.processes;

export function ProcessesPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const canWrite = perms.has("cmdb.asset:write");
  const confirm = useConfirm();
  const list = useListState();

  const [editing, setEditing] = useState<ProcessDef | "new" | null>(null);
  const [hostNames, setHostNames] = useState<string[]>([]);
  const [form] = Form.useForm<Omit<ProcessInput, "hostNames">>();

  const query = useProcesses(env);

  const save = useAction((v: ProcessInput) => saveProcess(env, editing && editing !== "new" ? editing.id : undefined, v), {
    invalidate: [assetKeys.processes(env)],
    success: P.saved,
    onSuccess: () => setEditing(null),
  });
  const del = useAction((id: string) => deleteProcess(env, id), {
    invalidate: [assetKeys.processes(env)],
    success: P.removed,
  });

  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => !k || r.name.toLowerCase().includes(k) || (r.processName ?? "").toLowerCase().includes(k));
  }, [query.data, list.q]);

  const openNew = () => {
    form.resetFields();
    form.setFieldsValue({ name: "", processName: "", port: 0, workDir: "" });
    setHostNames([]);
    setEditing("new");
  };

  const openEdit = (r: ProcessDef) => {
    form.setFieldsValue({
      name: r.name,
      processName: r.processName ?? "",
      port: r.port ?? 0,
      workDir: r.workDir ?? "",
    });
    setHostNames(r.hostNames ?? []);
    setEditing(r);
  };

  const submit = async () => {
    const v = await form.validateFields();
    await save.mutateAsync({
      name: v.name.trim(),
      processName: (v.processName ?? "").trim(),
      port: Number(v.port ?? 0),
      workDir: (v.workDir ?? "").trim(),
      hostNames,
    });
  };

  const cols: Column<ProcessDef>[] = [
    { key: "name", title: P.cols.name, dataIndex: "name", ellipsis: true },
    { key: "proc", title: P.cols.process, width: 160, render: (_, r) => (r.processName ? <Mono>{r.processName}</Mono> : msg.common.empty) },
    { key: "port", title: P.cols.port, width: 100, align: "right", render: (_, r) => (r.port ? <Mono>{String(r.port)}</Mono> : msg.common.empty) },
    { key: "dir", title: P.cols.dir, ellipsis: true, render: (_, r) => (r.workDir ? <Mono>{r.workDir}</Mono> : msg.common.empty) },
    { key: "hosts", title: P.cols.hosts, width: 110, align: "right", render: (_, r) => P.hostsCount((r.hostNames ?? []).length) },
    { key: "upd", title: P.cols.updated, width: TIME_WIDTH, keepWidth: true, render: (_, r) => (r.updatedAt ? <Time value={r.updatedAt} /> : msg.common.empty) },
    {
      key: "ops",
      title: P.cols.actions,
      width: 140,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && { key: "edit", label: P.edit, onClick: () => openEdit(r) },
            canWrite && {
              key: "del",
              label: P.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: P.removeTitle(r.name),
                  content: P.removeBody,
                  okText: P.remove,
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
        search={{ value: list.q, onChange: list.setQ, placeholder: P.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={canWrite ? <Button type="primary" icon={<Plus size={15} />} onClick={openNew}>{P.add}</Button> : undefined}
      />
      <DataTable<ProcessDef>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.q.trim() ? { title: P.noMatch } : { title: P.empty, description: P.emptyDesc }}
      />
      <FormDrawer
        open={editing !== null}
        title={editing === "new" ? P.addTitle : P.editTitle}
        size={720}
        submitting={save.isPending}
        onClose={() => setEditing(null)}
        onSubmit={() => void submit()}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={P.name} rules={[{ required: true, message: msg.assets.models.required(P.name) }]}>
            <Input />
          </Form.Item>
          <Form.Item name="processName" label={P.process} extra={P.processHelp}>
            <Input />
          </Form.Item>
          <Form.Item name="port" label={P.port}>
            <InputNumber min={0} max={65535} />
          </Form.Item>
          <Form.Item name="workDir" label={P.dir}>
            <Input />
          </Form.Item>
          <Form.Item label={P.hosts}>
            <HostPicker env={env} value={hostNames} onChange={setHostNames} valueKey="hostName" />
          </Form.Item>
        </Form>
      </FormDrawer>
    </Card>
  );
}
