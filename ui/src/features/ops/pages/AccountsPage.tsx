// 执行账号（DESIGN.md 7.10，P1）：管理环境执行账号，凭据加密保存只写不读。
import { useMemo, useState } from "react";
import { Button, Form, Input, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { createExecutionAccount, deleteExecutionAccount, opsKeys, useExecutionAccounts, type ExecutionAccount } from "../api";

const A = msg.ops.accounts;

interface AccountFormValues {
  name: string;
  username: string;
  authKind: string;
  secret?: string;
  description?: string;
}

export function AccountsPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const list = useListState();
  const canWrite = perms.has("ops.account:write");

  const query = useExecutionAccounts(env);
  const [open, setOpen] = useState(false);
  const [form] = Form.useForm<AccountFormValues>();
  const authKind = Form.useWatch("authKind", form) ?? "os_user";

  const create = useAction((v: AccountFormValues) => createExecutionAccount(env, v), {
    invalidate: [opsKeys.accounts(env)],
    success: A.created,
    onSuccess: () => {
      setOpen(false);
      form.resetFields();
    },
  });

  const del = useAction((id: string) => deleteExecutionAccount(env, id), {
    invalidate: [opsKeys.accounts(env)],
    success: A.removed,
  });

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => !kw || r.name.toLowerCase().includes(kw) || r.username.toLowerCase().includes(kw));
  }, [query.data, list.q]);

  const cols: Column<ExecutionAccount>[] = [
    { key: "name", title: A.cols.name, dataIndex: "name" },
    { key: "user", title: A.cols.username, width: 150, render: (_, r) => <Mono>{r.username}</Mono> },
    { key: "kind", title: A.cols.authKind, width: 132, render: (_, r) => <Tag>{A.authKinds[r.authKind] ?? r.authKind}</Tag> },
    {
      key: "sec",
      title: A.cols.secret,
      width: 132,
      render: (_, r) => <StatusDot tone={r.hasSecret ? "success" : "neutral"}>{r.hasSecret ? A.hasSecret : A.noSecret}</StatusDot>,
    },
    { key: "desc", title: A.cols.description, dataIndex: "description", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
    { key: "upd", title: A.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: A.cols.actions,
      width: 100,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite
              ? {
                  key: "del",
                  label: A.remove,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: A.removeTitle(r.name),
                      content: A.removeBody,
                      okText: A.remove,
                      danger: true,
                      onOk: () => del.mutateAsync(r.id),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: A.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canWrite ? (
            <Button
              type="primary"
              icon={<Plus size={15} />}
              onClick={() => {
                form.resetFields();
                form.setFieldsValue({ authKind: "os_user" });
                setOpen(true);
              }}
            >
              {A.add}
            </Button>
          ) : undefined
        }
      />
      <DataTable<ExecutionAccount>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: A.noMatch } : { title: A.empty, description: A.emptyDesc }}
      />

      <FormDrawer
        open={open}
        title={A.addTitle}
        size={480}
        submitting={create.isPending}
        onClose={() => setOpen(false)}
        onSubmit={async () => {
          const v = await form.validateFields();
          await create.mutateAsync({
            name: v.name.trim(),
            username: v.username.trim(),
            authKind: v.authKind,
            secret: v.secret || undefined,
            description: (v.description ?? "").trim() || undefined,
          });
        }}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={A.name} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="username" label={A.username} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="authKind" label={A.authKind} rules={[{ required: true }]}>
            <Select options={Object.entries(A.authKinds).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
          {authKind !== "os_user" && (
            <Form.Item name="secret" label={A.secret} extra={A.secretHelp}>
              {authKind === "ssh_key" ? <Input.TextArea rows={4} /> : <Input.Password />}
            </Form.Item>
          )}
          <Form.Item name="description" label={A.description}>
            <Input.TextArea rows={2} />
          </Form.Item>
        </Form>
      </FormDrawer>
    </Card>
  );
}
