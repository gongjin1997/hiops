// 执行账号（DESIGN.md 7.10，P1）：管理环境执行账号，凭据加密保存只写不读。
import { useLayoutEffect, useRef, useState } from "react";
import { App, Button, Form, Input, Select, Skeleton } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useQueryClient } from "@tanstack/react-query";
import { Notice } from "@/components/Notice/Notice";
import { authKeys, useMe, useNavigation, type Me, type Navigation } from "@/lib/auth";
import { envKeys, useEnvironments, useRequiredEnvId, type Environment } from "@/lib/env";
import { ApiError, isApiError } from "@/lib/request/errors";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import { createExecutionAccount, deleteExecutionAccount, opsKeys, useExecutionAccountPage, type ExecutionAccount } from "../api";

const A = msg.ops.accounts;

interface AccountFormValues {
  name: string;
  username: string;
  authKind: string;
  secret?: string;
  description?: string;
}

const labels = { name: A.name, username: A.username, authKind: A.authKind, secret: A.secret, description: A.description };
type Field = keyof AccountFormValues;

function access(env: string, nav?: Navigation, me?: Me, envs?: Environment[]) {
  const user = me?.user;
  const app = envs?.find(e => e.id === env)?.appId;
  if (!user?.id || !app || !nav || nav.environmentId !== env || !nav.permissions?.includes("ops.record:read")) return;
  const canWrite = nav.permissions.includes("ops.account:write");
  return { canWrite, key: JSON.stringify([env, app, user.subjectType, user.id, canWrite]) };
}

// 仅允许当前表单实际可见的键。响应原文、未知字段名及凭据都不进入 mutation 状态。
function feedback(err: unknown, authKind: string) {
  const status = isApiError(err) ? err.status : 0;
  const issues = isApiError(err) && status === 422 ? err.fieldErrors : [];
  const fields = issues.flatMap(issue => {
    const field = issue.field;
    if (!Object.hasOwn(labels, field) || (field === "secret" && authKind === "os_user")) return [];
    const label = labels[field as Field];
    return [{ field, message: field === "name" || field === "username"
      ? msg.common.fieldRequired(label) : label + msg.common.titleSep + msg.ops.accountChoice.changed }];
  });
  const banner = !fields.length || fields.length !== issues.length;
  const hint = status === 500 ? errorText(err) : status === 403 ? msg.ops.accountChoice.contact :
    status === 401 ? msg.common.errors.sessionEnded : status === 422 ? msg.ops.accountChoice.changed :
    status ? msg.common.errors.operationFailed(status) : msg.common.errors.network;
  return new ApiError(status, hint, "", { fields, banner });
}

export function AccountsPage() {
  const env = useRequiredEnvId();
  const nav = useNavigation(env);
  const me = useMe();
  const envs = useEnvironments();
  const session = !nav.error && !me.error && !envs.error && access(env, nav.data, me.data, envs.data);
  if (!session) {
    if (me.isLoading || nav.isLoading || envs.isLoading) return <Skeleton active />;
    return <Notice type="warning">{msg.ops.accountChoice.denied}</Notice>;
  }
  return <Accounts key={session.key} env={env} scope={session.key} canWrite={session.canWrite} />;
}

function Accounts({ env, scope, canWrite }: { env: string; scope: string; canWrite: boolean }) {
  const client = useQueryClient();
  const { message } = App.useApp();
  const confirm = useConfirm();
  const list = useListState();
  const active = useRef(false);
  useLayoutEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);
  const current = () => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    const me = client.getQueryState<Me>(authKeys.me);
    const envs = client.getQueryState<Environment[]>(envKeys.list);
    return active.current && !nav?.error && !me?.error && !envs?.error &&
      access(env, nav?.data, me?.data, envs?.data)?.key === scope;
  };
  const query = useExecutionAccountPage(env, scope, list.page, list.pageSize, list.q);
  const data = query.error || query.isFetching ? undefined : query.data;
  const status = isApiError(query.error) ? query.error.status : undefined;
  const invalidPage = status === 400;
  const denied = status === 401 || status === 403 || status === 404;
  // 其他人删掉了尾页，或从过期链接打开时，按服务端总数回到有效页。
  useLayoutEffect(() => {
    if (!data || data.items.length || list.page <= 1) return;
    list.setPage(Math.max(1, Math.ceil(data.total / list.pageSize)));
  }, [data, list]);
  const [open, setOpen] = useState(false);
  const [form] = Form.useForm<AccountFormValues>();
  const authKind = Form.useWatch("authKind", form) ?? "os_user";
  const [banner, setBanner] = useState("");
  const locked = useRef(false);
  useLayoutEffect(() => {
    if (denied && open) {
      form.resetFields();
      setOpen(false);
    }
  }, [denied, open, form]);

  // 不把表单值传给 mutate。失败只保留非敏感草稿，成功后重新读取本环境账号。
  const create = useAction(async () => {
    if (!current() || !canWrite || !open) throw new Error(msg.ops.accountChoice.changed);
    const v = form.getFieldsValue();
    const name = v.name.trim();
    const username = v.username.trim();
    try {
      const account = await createExecutionAccount(env, {
        name, username, authKind: v.authKind,
        secret: v.authKind === "os_user" ? undefined : v.secret || undefined,
        description: v.description?.trim() || undefined,
      });
      if (!current()) throw new Error(msg.ops.accountChoice.changed);
      if (!account?.id || account.envId !== env || account.name !== name || account.username !== username ||
        account.authKind !== v.authKind || "secret" in account) throw new ApiError(409, "");
      return account.id;
    } catch (err) {
      if (!current()) throw new Error(msg.ops.accountChoice.changed);
      form.resetFields(["secret"]);
      throw feedback(err, v.authKind);
    }
  }, {
    form, errorToast: false,
    invalidate: () => current() ? [opsKeys.accounts(env)] : [],
  });

  // 等提交锁解除、表单字段重新启用后再聚焦。
  useLayoutEffect(() => {
    const failure = create.error;
    if (!open || create.isPending || !isApiError(failure) || !failure.fieldErrors.length) return;
    const field = failure.fieldErrors[0].field as Field;
    form.scrollToField(field, { block: "center", focus: true });
  }, [create.error, create.isPending, open, form]);

  const submit = () => {
    if (locked.current || !current() || !canWrite || !open) return;
    locked.current = true;
    setBanner("");
    create.mutate(undefined, {
      onSuccess: () => {
        if (!current()) return;
        form.resetFields();
        setOpen(false);
        if (list.filtered || list.page !== 1) list.reset();
        void message.success(A.created);
      },
      onError: error => {
        if (!current() || !isApiError(error)) return;
        if (error.details.banner) setBanner(error.message);
      },
      onSettled: () => { locked.current = false; },
    });
  };

  const del = useAction((id: string) => deleteExecutionAccount(env, id), {
    invalidate: [opsKeys.accounts(env)],
    success: A.removed,
  });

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
        search={{ value: list.q, onChange: q => { if (current()) list.setQ(q); }, placeholder: A.search }}
        filtered={list.filtered || invalidPage}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canWrite && data ? (
            <Button
              type="primary"
              icon={<Plus size={15} />}
              onClick={() => {
                setBanner("");
                create.reset();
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
        data={data?.items}
        total={data?.total}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={data ? list.setPage : undefined}
        rowKey={(r) => r.id}
        query={{ isLoading: query.isFetching, isFetching: query.isFetching, error: query.error,
          refetch: invalidPage ? list.reset : query.refetch }}
        noFoot={!data}
        empty={list.filtered ? { title: A.noMatch } : { title: A.empty, description: A.emptyDesc }}
      />

      <FormDrawer
        open={open && canWrite && !denied}
        title={A.addTitle}
        size={480}
        submitting={create.isPending}
        onClose={() => {
          if (locked.current) return;
          form.resetFields();
          setBanner("");
          setOpen(false);
        }}
        onSubmit={() => { if (!locked.current) form.submit(); }}
      >
        {banner && <Notice type="error">{banner}</Notice>}
        <Form form={form} layout="vertical" disabled={create.isPending} clearOnDestroy
          initialValues={{ authKind: "os_user" }} onFinish={submit} scrollToFirstError={{ block: "center", focus: true }}
          onValuesChange={changed => {
            if (Object.hasOwn(changed, "authKind")) form.resetFields(["secret"]);
            if (banner) setBanner("");
          }}>
          <Form.Item name="name" label={A.name} rules={[{ required: true, whitespace: true, message: msg.common.fieldRequired(A.name) }]}>
            <Input />
          </Form.Item>
          <Form.Item name="username" label={A.username} rules={[{ required: true, whitespace: true, message: msg.common.fieldRequired(A.username) }]}>
            <Input />
          </Form.Item>
          <Form.Item name="authKind" label={A.authKind} rules={[{ required: true }]}>
            <Select options={Object.entries(A.authKinds).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
          {authKind !== "os_user" && (
            <Form.Item key={authKind} name="secret" label={A.secret} extra={A.secretHelp} preserve={false}>
              {authKind === "ssh_key" ? <Input.TextArea rows={4} autoComplete="off" spellCheck={false} /> :
                <Input.Password autoComplete="new-password" visibilityToggle={false} />}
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
