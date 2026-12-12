// 环境详情 · 部署目标与应用分区（DESIGN.md 7.7）：不暴露已废弃的受保护审批开关（D24）。
import { useEffect, useState } from "react";
import { Button, Form, Input } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { errorText, useAction } from "@/lib/query/action";
import { adminApi, adminKeys, useEnvSettings, type EnvApp, type EnvTarget } from "../api";
import s from "../admin.module.css";

const T = msg.admin.env.targets;
const AP = msg.admin.env.apps;
const C = msg.admin.common;

export function EnvTargetsSection({ envId }: { envId: string }) {
  const perms = usePermissions(envId);
  const canWrite = perms.has("env.settings:write") || perms.has("system.environment:write");
  const settings = useEnvSettings(envId);
  const [drawer, setDrawer] = useState<{ open: boolean; editing: EnvTarget | null }>({ open: false, editing: null });

  const columns: Column<EnvTarget>[] = [
    { key: "name", title: T.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "slug", title: T.cols.slug, width: 180, render: (_, r) => <Mono>{r.slug}</Mono> },
    { key: "rev", title: T.cols.revision, width: 96, render: (_, r) => `V${r.revision}` },
    {
      key: "ops",
      title: T.cols.actions,
      width: 96,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[{ key: "edit", label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) }]}
          />
        ) : null,
    },
  ];

  return (
    <>
      <Toolbar
        updatedAt={settings.dataUpdatedAt || undefined}
        onRefresh={() => void settings.refetch()}
        refreshing={settings.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({ open: true, editing: null })}>
              {T.add}
            </Button>
          )
        }
      />
      <DataTable<EnvTarget>
        inset
        rowKey={(r) => r.slug}
        columns={columns}
        data={settings.data?.environments ?? []}
        query={settings}
        empty={{ title: T.emptyTitle }}
      />
      <TargetDrawer
        envId={envId}
        open={drawer.open}
        editing={drawer.editing}
        onClose={() => setDrawer({ open: false, editing: null })}
      />
    </>
  );
}

function TargetDrawer({
  envId,
  open,
  editing,
  onClose,
}: {
  envId: string;
  open: boolean;
  editing: EnvTarget | null;
  onClose: () => void;
}) {
  const [form] = Form.useForm<{ slug: string; name: string }>();
  useEffect(() => {
    if (!open) return;
    form.setFieldsValue(editing ? { slug: editing.slug, name: editing.name } : { slug: "", name: "" });
  }, [open, editing, form]);

  const save = useAction(
    (vals: { slug: string; name: string }) =>
      adminApi.settingsCommand(envId, {
        action: "environment",
        slug: editing ? editing.slug : vals.slug.trim(),
        name: vals.name.trim(),
        protected: editing ? editing.protected : vals.slug.trim().toLowerCase() === "production",
        revision: editing?.revision ?? 0,
      }),
    {
      invalidate: [adminKeys.envSettings(envId)],
      success: T.saved,
      errorToast: false,
      onSuccess: onClose,
    },
  );

  return (
    <FormDrawer
      open={open}
      size={480}
      title={editing ? T.editTitle(editing.name) : T.add}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}
    >
      <Form form={form} layout="vertical" requiredMark="optional">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="slug" label={T.slugLabel} rules={[{ required: true, message: T.slugRequired }]}>
          <Input placeholder={T.slugPlaceholder} disabled={!!editing} maxLength={64} />
        </Form.Item>
        <Form.Item name="name" label={T.nameLabel} rules={[{ required: true, message: T.nameRequired }]}>
          <Input maxLength={64} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}

export function EnvAppsSection({ envId }: { envId: string }) {
  const perms = usePermissions(envId);
  const confirm = useConfirm();
  const canWrite = perms.has("env.settings:write") || perms.has("system.environment:write");
  const settings = useEnvSettings(envId);
  const [drawer, setDrawer] = useState<{ open: boolean; editing: EnvApp | null }>({ open: false, editing: null });

  const toggleArchive = useAction(
    (app: EnvApp) =>
      adminApi.settingsCommand(envId, {
        action: "app",
        slug: app.slug,
        name: app.name,
        description: app.description,
        archived: !app.archived,
        revision: app.revision,
      }),
    {
      invalidate: [adminKeys.envSettings(envId)],
      success: AP.saved,
    },
  );

  const onArchive = (app: EnvApp) => {
    if (!app.archived) {
      void confirm({
        title: AP.archiveConfirm(app.name),
        content: AP.archiveDesc,
        okText: AP.archive,
        warning: true,
        onOk: () => toggleArchive.mutateAsync(app),
      });
    } else {
      toggleArchive.mutate(app);
    }
  };

  const columns: Column<EnvApp>[] = [
    { key: "name", title: AP.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "slug", title: AP.cols.slug, width: 168, render: (_, r) => <Mono>{r.slug}</Mono> },
    {
      key: "status",
      title: AP.cols.status,
      width: 108,
      render: (_, r) => <StatusDot tone={r.archived ? "neutral" : "success"}>{r.archived ? AP.archived : AP.active}</StatusDot>,
    },
    { key: "desc", title: AP.cols.description, render: (_, r) => r.description || msg.common.empty },
    {
      key: "ops",
      title: AP.cols.actions,
      width: 148,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: "edit", label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) },
              { key: "arch", label: r.archived ? AP.unarchive : AP.archive, onClick: () => onArchive(r) },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <>
      <Toolbar
        updatedAt={settings.dataUpdatedAt || undefined}
        onRefresh={() => void settings.refetch()}
        refreshing={settings.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({ open: true, editing: null })}>
              {AP.add}
            </Button>
          )
        }
      />
      <DataTable<EnvApp>
        inset
        rowKey={(r) => r.slug}
        columns={columns}
        data={settings.data?.applications ?? []}
        query={settings}
        empty={{ title: AP.emptyTitle }}
      />
      <AppDrawer
        envId={envId}
        open={drawer.open}
        editing={drawer.editing}
        onClose={() => setDrawer({ open: false, editing: null })}
      />
    </>
  );
}

function AppDrawer({
  envId,
  open,
  editing,
  onClose,
}: {
  envId: string;
  open: boolean;
  editing: EnvApp | null;
  onClose: () => void;
}) {
  const [form] = Form.useForm<{ slug: string; name: string; description: string }>();
  useEffect(() => {
    if (!open) return;
    form.setFieldsValue(
      editing
        ? { slug: editing.slug, name: editing.name, description: editing.description }
        : { slug: "", name: "", description: "" },
    );
  }, [open, editing, form]);

  const save = useAction(
    (vals: { slug: string; name: string; description: string }) =>
      adminApi.settingsCommand(envId, {
        action: "app",
        slug: editing ? editing.slug : vals.slug.trim(),
        name: vals.name.trim(),
        description: vals.description.trim(),
        archived: editing?.archived ?? false,
        revision: editing?.revision ?? 0,
      }),
    {
      invalidate: [adminKeys.envSettings(envId)],
      success: AP.saved,
      errorToast: false,
      onSuccess: onClose,
    },
  );

  return (
    <FormDrawer
      open={open}
      size={480}
      title={editing ? AP.editTitle(editing.name) : AP.add}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}
    >
      <Form form={form} layout="vertical" requiredMark="optional">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="slug" label={AP.slugLabel} rules={[{ required: true, message: AP.slugRequired }]}>
          <Input placeholder={AP.slugPlaceholder} disabled={!!editing} maxLength={64} />
        </Form.Item>
        <Form.Item name="name" label={AP.nameLabel} rules={[{ required: true, message: AP.nameRequired }]}>
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="description" label={AP.descLabel}>
          <Input.TextArea rows={3} maxLength={500} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
