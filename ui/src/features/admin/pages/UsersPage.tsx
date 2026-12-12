// 用户管理列表（DESIGN.md 7.17，P1）：仅用户列表，不显示已下线的用户组、服务账号和角色权限（D24）。
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate } from "react-router";
import { Button, Form, Input, Modal, Switch } from "antd";
import { Plus, RefreshCw } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { OneTimeSecret } from "@/components/Overlay/OneTimeSecret";
import { PasswordRules, passwordValid } from "@/components/Password/PasswordRules";
import { StatusDot, StatusTag, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useMe, usePermissions } from "@/lib/auth";
import { useListState } from "@/lib/list";
import { errorText, useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import type { Tone } from "@/lib/status";
import { adminApi, adminKeys, useAdminAccounts, type AccountCredentialResult, type AdminAccount } from "../api";
import { generateTempPassword } from "../util";
import s from "../admin.module.css";

const U = msg.admin.users;
const C = msg.admin.common;

const statusTone = (st: string): Tone =>
  st === "active" ? "success" : st === "pending" ? "warning" : "neutral";

export function UsersPage() {
  const navigate = useNavigate();
  const me = useMe();
  const perms = usePermissions(undefined);
  const confirm = useConfirm();
  const canWrite = perms.has("system.user:write");
  const list = useListState({ filterKeys: ["status", "role"] });
  const accounts = useAdminAccounts();

  const [drawer, setDrawer] = useState<{ open: boolean; editing: AdminAccount | null }>({ open: false, editing: null });
  const [issuedSecret, setIssuedSecret] = useState<{ name: string; secret: string; expiresAt?: number } | null>(null);
  const [resetPendingName, setResetPendingName] = useState<string | null>(null);

  const rows = useMemo(() => {
    const kw = list.q.toLowerCase();
    const st = list.filters.status;
    const role = list.filters.role;
    return (accounts.data ?? []).filter((a) => {
      if (st && a.status !== st) return false;
      if (role === "admin" && !a.isAdmin) return false;
      if (role === "member" && a.isAdmin) return false;
      if (!kw) return true;
      return a.name.toLowerCase().includes(kw) || a.username.toLowerCase().includes(kw);
    });
  }, [accounts.data, list.q, list.filters.status, list.filters.role]);

  const toggleStatus = useAction(
    (a: AdminAccount) => adminApi.updateAccount(a.id, { enabled: a.status === "disabled" }),
    {
      invalidate: [adminKeys.accounts],
      success: (_, a) => (a.status === "disabled" ? U.enabledMsg : U.disabledMsg),
    },
  );

  const unlock = useAction((id: string) => adminApi.unlockAccount(id), {
    invalidate: [adminKeys.accounts],
    success: U.unlocked,
  });

  const revokeAll = useAction((id: string) => adminApi.revokeAllSessions(id), {
    success: U.sessionsRevoked,
  });

  const resetCred = useAction((a: AdminAccount) => adminApi.resetAccountCredential(a.id), {
    invalidate: [adminKeys.accounts],
    onSuccess: (res: AccountCredentialResult, a: AdminAccount) => {
      if (res.temporaryPassword) {
        setIssuedSecret({
          name: a.name,
          secret: res.temporaryPassword,
          expiresAt: res.expiresAt ? Date.parse(res.expiresAt) : undefined,
        });
      } else {
        setResetPendingName(a.name);
      }
    },
  });

  const columns: Column<AdminAccount>[] = [
    {
      key: "name",
      title: U.cols.name,
      render: (_, r) => (
        <Link to={`/console/admin/users/${enc(r.id)}/profile`} className={s.strong}>
          {r.name}
        </Link>
      ),
    },
    { key: "username", title: U.cols.username, width: 168, render: (_, r) => <Mono>{r.username}</Mono> },
    {
      key: "status",
      title: U.cols.status,
      width: 176,
      render: (_, r) => (
        <div className={s.inlineRow}>
          <StatusDot tone={statusTone(r.status)}>{U.statuses[r.status] ?? r.status}</StatusDot>
          {r.status === "pending" && (
            <StatusTag tone="warning" icon={false}>
              {U.mustChangeTag}
            </StatusTag>
          )}
        </div>
      ),
    },
    {
      key: "source",
      title: U.cols.source,
      width: 108,
      render: (_, r) => <Tag outline>{U.sources[r.credentialType] ?? r.credentialType}</Tag>,
    },
    {
      key: "isAdmin",
      title: U.cols.isAdmin,
      width: 120,
      render: (_, r) => (r.isAdmin ? <StatusTag tone="processing" icon={false}>{U.platformAdmin}</StatusTag> : U.member),
    },
    {
      key: "ops",
      title: U.cols.actions,
      width: canWrite ? 220 : 88,
      render: (_, r) => {
        const isSelf = me.data?.user.id === r.id;
        return (
          <RowActions
            actions={[
              { key: "detail", label: C.detail, onClick: () => navigate(`/console/admin/users/${enc(r.id)}/profile`) },
              canWrite && { key: "edit", label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) },
              canWrite && {
                key: "reset",
                label: U.resetPwd,
                disabled: isSelf || r.status === "disabled",
                disabledReason: isSelf ? U.selfBlocked : U.resetDisabledBlocked,
                onClick: () => resetCred.mutate(r),
              },
              canWrite && { key: "unlock", label: U.unlock, onClick: () => unlock.mutate(r.id) },
              canWrite && {
                key: "toggle",
                label: r.status === "disabled" ? U.enable : U.disable,
                danger: r.status !== "disabled",
                disabled: isSelf,
                disabledReason: U.selfBlocked,
                onClick: () =>
                  void confirm({
                    title: r.status === "disabled" ? U.enableTitle(r.name) : U.disableTitle(r.name),
                    content: r.status === "disabled" ? U.enableBody : U.disableBody,
                    okText: r.status === "disabled" ? U.enable : U.disable,
                    danger: r.status !== "disabled",
                    warning: r.status === "disabled",
                    onOk: () => toggleStatus.mutateAsync(r),
                  }),
              },
              canWrite && {
                key: "revoke",
                label: U.revokeSessions,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: U.revokeTitle(r.name),
                    content: U.revokeBody,
                    okText: U.revokeSessions,
                    danger: true,
                    onOk: () => revokeAll.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        );
      },
    },
  ];

  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: U.search }}
        filters={[
          {
            key: "status",
            label: U.statusFilter,
            value: list.filters.status,
            onChange: (v) => list.setFilter("status", v),
            options: Object.entries(U.statuses).map(([value, label]) => ({ value, label })),
          },
          {
            key: "role",
            label: U.roleFilter,
            value: list.filters.role,
            onChange: (v) => list.setFilter("role", v),
            options: [
              { value: "admin", label: U.platformAdmin },
              { value: "member", label: U.member },
            ],
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={accounts.dataUpdatedAt || undefined}
        onRefresh={() => void accounts.refetch()}
        refreshing={accounts.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({ open: true, editing: null })}>
              {U.create}
            </Button>
          )
        }
      />
      <DataTable<AdminAccount>
        inset
        rowKey={(r) => r.id}
        columns={columns}
        data={rows}
        query={accounts}
        empty={
          list.filtered
            ? { title: U.noMatch, action: <Button size="small" onClick={list.reset}>{msg.common.reset}</Button> }
            : { title: U.emptyTitle }
        }
      />
      <UserFormDrawer
        open={drawer.open}
        editing={drawer.editing}
        isSelf={!!drawer.editing && me.data?.user.id === drawer.editing.id}
        onClose={() => setDrawer({ open: false, editing: null })}
        onCreated={(name, secret, expiresAt) => setIssuedSecret({ name, secret, expiresAt })}
      />
      <Modal
        open={!!issuedSecret}
        title={issuedSecret ? U.tempSecretTitle(issuedSecret.name) : ""}
        onCancel={() => setIssuedSecret(null)}
        footer={<Button type="primary" onClick={() => setIssuedSecret(null)}>{C.close}</Button>}
        width={520}
      >
        {issuedSecret && (
          <OneTimeSecret
            secret={issuedSecret.secret}
            warning={U.tempSecretWarning}
            expiresAt={issuedSecret.expiresAt}
          />
        )}
      </Modal>
      <Modal
        open={!!resetPendingName}
        title={U.resetPendingTitle}
        onCancel={() => setResetPendingName(null)}
        footer={<Button type="primary" onClick={() => setResetPendingName(null)}>{C.close}</Button>}
        width={520}
      >
        <Notice type="warning">{U.resetPendingNotice}</Notice>
      </Modal>
    </PageCard>
  );
}

interface UserFormVals {
  username: string;
  name: string;
  email: string;
  isAdmin: boolean;
  initialPassword: string;
}

function UserFormDrawer({
  open,
  editing,
  isSelf,
  onClose,
  onCreated,
}: {
  open: boolean;
  editing: AdminAccount | null;
  isSelf: boolean;
  onClose: () => void;
  onCreated: (name: string, tempPassword: string, expiresAt?: number) => void;
}) {
  const [form] = Form.useForm<UserFormVals>();
  const pwd = Form.useWatch("initialPassword", form) ?? "";

  useEffect(() => {
    if (!open) return;
    if (editing) {
      form.setFieldsValue({
        username: editing.username,
        name: editing.name,
        email: "",
        isAdmin: editing.isAdmin,
        initialPassword: "",
      });
    } else {
      form.setFieldsValue({
        username: "",
        name: "",
        email: "",
        isAdmin: false,
        initialPassword: generateTempPassword(),
      });
    }
  }, [open, editing, form]);

  const save = useAction(
    async (vals: UserFormVals) => {
      if (editing) {
        return adminApi.updateAccount(editing.id, {
          name: vals.name.trim(),
          isAdmin: isSelf ? undefined : vals.isAdmin,
        });
      }
      const res = await adminApi.createAccount({
        username: vals.username.trim(),
        name: vals.name.trim(),
        email: vals.email.trim() || undefined,
        isAdmin: vals.isAdmin,
        initialPassword: vals.initialPassword,
        mustChangePassword: true,
      });
      return { res, tempPassword: res.temporaryPassword || vals.initialPassword, name: vals.name.trim() };
    },
    {
      invalidate: [adminKeys.accounts],
      success: editing ? U.updated : U.created,
      errorToast: false,
      onSuccess: (out) => {
        onClose();
        if (!editing && out && typeof out === "object" && "tempPassword" in out) {
          onCreated(out.name, out.tempPassword, Date.now() + 24 * 3600 * 1000);
        }
      },
    },
  );

  const onSubmit = async () => {
    const vals = await form.validateFields();
    if (!editing && !passwordValid(vals.initialPassword)) return;
    save.mutate(vals);
  };

  return (
    <FormDrawer
      open={open}
      size={480}
      title={editing ? U.editTitle(editing.name) : U.create}
      submitText={editing ? C.save : C.create}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => void onSubmit()}
    >
      <Form form={form} layout="vertical" requiredMark="optional">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item
          name="username"
          label={U.form.username}
          rules={[{ required: true, message: U.form.usernameRequired }]}
        >
          <Input placeholder={U.form.usernamePlaceholder} disabled={!!editing} maxLength={32} autoComplete="off" />
        </Form.Item>
        <Form.Item name="name" label={U.form.name} rules={[{ required: true, message: U.form.nameRequired }]}>
          <Input placeholder={U.form.namePlaceholder} maxLength={64} />
        </Form.Item>
        {!editing && (
          <Form.Item name="email" label={U.form.email}>
            <Input placeholder={U.form.emailPlaceholder} maxLength={128} />
          </Form.Item>
        )}
        <Form.Item name="isAdmin" label={U.form.isAdmin} valuePropName="checked" extra={U.form.isAdminHelp}>
          <Switch disabled={isSelf} />
        </Form.Item>
        {!editing && (
          <>
            <Form.Item
              name="initialPassword"
              label={U.form.initialPwd}
              extra={U.form.initialPwdHelp}
              rules={[{ required: true, validator: (_, v: string) => (passwordValid(v ?? "") ? Promise.resolve() : Promise.reject(new Error(U.form.initialPwdHelp))) }]}
            >
              <Input.Password
                autoComplete="new-password"
                addonAfter={
                  <Button
                    type="text"
                    size="small"
                    icon={<RefreshCw size={14} aria-hidden />}
                    onClick={() => form.setFieldValue("initialPassword", generateTempPassword())}
                  >
                    {U.form.regenerate}
                  </Button>
                }
              />
            </Form.Item>
            <PasswordRules value={pwd} />
          </>
        )}
      </Form>
    </FormDrawer>
  );
}
