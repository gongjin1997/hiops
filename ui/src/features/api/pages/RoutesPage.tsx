// 接口路由与上游服务（DESIGN.md 7.10，P1）：两页签“路由”“上游服务”；上游写操作需 gateway.upstream:write 且修改/删除走 L2 确认。
import { useMemo, useState } from "react";
import { Button, Form, Input, InputNumber, Select, Switch } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { CardTabs } from "@/components/Tabs/Tabs";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import {
  gatewayApi,
  gatewayKeys,
  useGatewayRouters,
  useGatewayUpstreams,
  type GatewayRouter,
  type GatewayRouterInput,
  type GatewayUpstream,
  type GatewayUpstreamInput,
} from "../api";
import s from "../api.module.css";

const A = msg.api;
const RT = A.routes;

export function RoutesPage({ tab }: { tab: "routers" | "upstreams" }) {
  const env = useRequiredEnvId();
  const base = envHref(env, "api/routes");
  return (
    <PageCard>
      <CardTabs
        label={msg.shell.nav["api.routes"]}
        active={tab}
        items={[
          { key: "routers", label: RT.tabs.routers, to: `${base}/routers` },
          { key: "upstreams", label: RT.tabs.upstreams, to: `${base}/upstreams` },
        ]}
      />
      {tab === "routers" ? <RoutersTab env={env} /> : <UpstreamsTab env={env} />}
    </PageCard>
  );
}

function RoutersTab({ env }: { env: string }) {
  const perms = usePermissions(env);
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const confirm = useConfirm();
  const list = useListState();
  const routers = useGatewayRouters(env);
  const [drawer, setDrawer] = useState<{ item?: GatewayRouter } | null>(null);
  const canWrite = perms.has("gateway.rule:write");

  const rows = useMemo(() => {
    const q = list.q.toLowerCase();
    return (routers.data?.items ?? []).filter((r) => !q || r.name.toLowerCase().includes(q) || r.domainName.toLowerCase().includes(q));
  }, [routers.data, list.q]);

  const remove = useAction((id: string) => gatewayApi.deleteRouter(env, id), {
    success: RT.routers.deleted,
    invalidate: [gatewayKeys.routers(env)],
    errorToast: false,
  });

  const columns: Column<GatewayRouter>[] = [
    { key: "name", title: RT.routers.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "urlType", title: RT.routers.cols.urlType, width: 100, render: (_, r) => <Tag outline><Mono>{r.urlType}</Mono></Tag> },
    { key: "domain", title: RT.routers.cols.domain, render: (_, r) => <Mono>{r.domainName}</Mono> },
    { key: "isDefault", title: RT.routers.cols.isDefault, width: 96, render: (_, r) => (r.isDefault ? <Tag>{A.common.yes}</Tag> : msg.common.empty) },
    { key: "status", title: RT.routers.cols.status, width: 96, render: (_, r) => <StatusDot tone={r.enabled ? "success" : "neutral"}>{r.enabled ? A.common.enabled : A.common.disabled}</StatusDot> },
    { key: "updatedAt", title: RT.routers.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    ...(canWrite
      ? [{
        key: "ops",
        title: RT.routers.cols.actions,
        width: 120,
        render: (_: unknown, r: GatewayRouter) => (
          <RowActions
            actions={[
              { key: "edit", label: A.common.edit, onClick: () => setDrawer({ item: r }) },
              {
                key: "delete",
                label: A.common.delete,
                danger: true,
                onClick: () => void confirm({
                  title: RT.routers.deleteTitle(r.name),
                  content: RT.routers.deleteBody,
                  okText: A.common.delete,
                  danger: true,
                  typeToConfirm: isProd ? r.name : undefined,
                  onOk: () => remove.mutateAsync(r.id),
                }),
              },
            ]}
          />
        ),
      }]
      : []),
  ];

  return (
    <>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: RT.routers.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={routers.dataUpdatedAt}
        onRefresh={() => void routers.refetch()}
        refreshing={routers.isFetching}
        actions={canWrite && <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({})}>{RT.routers.create}</Button>}
      />
      <DataTable<GatewayRouter>
        columns={columns}
        rowKey={(r) => r.id}
        data={routers.data ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize) : undefined}
        query={routers}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(p, ps) => list.setPage(p, ps)}
        empty={{ title: RT.routers.emptyTitle, description: RT.routers.emptyDesc, action: canWrite ? <Button type="primary" onClick={() => setDrawer({})}>{RT.routers.create}</Button> : undefined }}
        noMatch={list.filtered && { title: RT.routers.noMatch, onClear: list.reset }}
        ariaLabel={RT.tabs.routers}
      />
      {canWrite && drawer && <RouterDrawer env={env} item={drawer.item} onClose={() => setDrawer(null)} />}
    </>
  );
}

function RouterDrawer({ env, item, onClose }: { env: string; item?: GatewayRouter; onClose: () => void }) {
  const [form] = Form.useForm<GatewayRouterInput>();
  const [dirty, setDirty] = useState(false);
  const save = useAction(
    (v: GatewayRouterInput) => {
      const body: GatewayRouterInput = { name: v.name.trim(), urlType: v.urlType, domainName: v.domainName.trim(), isDefault: !!v.isDefault };
      return item ? gatewayApi.updateRouter(env, item.id, body) : gatewayApi.createRouter(env, body);
    },
    { success: item ? RT.routers.saved : RT.routers.created, invalidate: [gatewayKeys.routers(env)], errorToast: false, onSuccess: onClose },
  );
  return (
    <FormDrawer open title={item ? RT.routers.edit(item.name) : RT.routers.create} onClose={onClose} onSubmit={() => form.submit()}
      submitting={save.isPending} submitText={item ? A.common.save : A.common.create} error={save.error ? errorText(save.error) : undefined} dirty={dirty}>
      <Form form={form} layout="vertical"
        initialValues={{ name: item?.name ?? "", urlType: item?.urlType ?? "https", domainName: item?.domainName ?? "", isDefault: item?.isDefault ?? false }}
        onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item name="name" label={RT.routers.name} rules={[{ required: true, whitespace: true, message: RT.routers.nameRequired }]}>
          <Input maxLength={128} autoFocus={!item} />
        </Form.Item>
        <Form.Item name="urlType" label={RT.routers.urlType} rules={[{ required: true }]}>
          <Select options={[{ value: "https", label: "HTTPS" }, { value: "http", label: "HTTP" }]} />
        </Form.Item>
        <Form.Item name="domainName" label={RT.routers.domain} rules={[{ required: true, whitespace: true, message: RT.routers.domainRequired }]}>
          <Input placeholder={RT.routers.domainPlaceholder} maxLength={256} spellCheck={false} />
        </Form.Item>
        <Form.Item name="isDefault" label={RT.routers.isDefault} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}

function UpstreamsTab({ env }: { env: string }) {
  const perms = usePermissions(env);
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const confirm = useConfirm();
  const list = useListState();
  const upstreams = useGatewayUpstreams(env);
  const [drawer, setDrawer] = useState<{ item?: GatewayUpstream } | null>(null);
  const canWrite = perms.has("gateway.upstream:write");

  const rows = useMemo(() => {
    const q = list.q.toLowerCase();
    return (upstreams.data?.items ?? []).filter((u) => !q || u.name.toLowerCase().includes(q) || u.alias.toLowerCase().includes(q) || u.baseUrl.toLowerCase().includes(q));
  }, [upstreams.data, list.q]);

  const remove = useAction((id: string) => gatewayApi.deleteUpstream(env, id), {
    success: RT.upstreams.deleted,
    invalidate: [gatewayKeys.upstreams(env)],
    errorToast: false,
  });

  const columns: Column<GatewayUpstream>[] = [
    { key: "name", title: RT.upstreams.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "alias", title: RT.upstreams.cols.alias, render: (_, r) => <Mono>{r.alias}</Mono> },
    { key: "baseUrl", title: RT.upstreams.cols.baseUrl, render: (_, r) => <Mono>{r.baseUrl}</Mono> },
    { key: "timeout", title: RT.upstreams.cols.timeout, width: 112, render: (_, r) => A.calls.ms(r.timeoutMs) },
    { key: "health", title: RT.upstreams.cols.healthPath, render: (_, r) => (r.healthCheckPath ? <Mono>{r.healthCheckPath}</Mono> : msg.common.empty) },
    { key: "status", title: RT.upstreams.cols.status, width: 96, render: (_, r) => <StatusDot tone={r.enabled ? "success" : "neutral"}>{r.enabled ? A.common.enabled : A.common.disabled}</StatusDot> },
    ...(canWrite
      ? [{
        key: "ops",
        title: RT.upstreams.cols.actions,
        width: 120,
        render: (_: unknown, r: GatewayUpstream) => (
          <RowActions
            actions={[
              { key: "edit", label: A.common.edit, onClick: () => setDrawer({ item: r }) },
              {
                key: "delete",
                label: A.common.delete,
                danger: true,
                onClick: () => void confirm({
                  title: RT.upstreams.deleteTitle(r.name),
                  content: RT.upstreams.deleteBody,
                  okText: A.common.delete,
                  danger: true,
                  typeToConfirm: isProd ? r.name : undefined,
                  onOk: () => remove.mutateAsync(r.id),
                }),
              },
            ]}
          />
        ),
      }]
      : []),
  ];

  return (
    <>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: RT.upstreams.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={upstreams.dataUpdatedAt}
        onRefresh={() => void upstreams.refetch()}
        refreshing={upstreams.isFetching}
        actions={canWrite && <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({})}>{RT.upstreams.create}</Button>}
      />
      <DataTable<GatewayUpstream>
        columns={columns}
        rowKey={(r) => r.id}
        data={upstreams.data ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize) : undefined}
        query={upstreams}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(p, ps) => list.setPage(p, ps)}
        empty={{ title: RT.upstreams.emptyTitle, description: RT.upstreams.emptyDesc, action: canWrite ? <Button type="primary" onClick={() => setDrawer({})}>{RT.upstreams.create}</Button> : undefined }}
        noMatch={list.filtered && { title: RT.upstreams.noMatch, onClear: list.reset }}
        ariaLabel={RT.tabs.upstreams}
      />
      {canWrite && drawer && <UpstreamDrawer env={env} item={drawer.item} onClose={() => setDrawer(null)} />}
    </>
  );
}

function UpstreamDrawer({ env, item, onClose }: { env: string; item?: GatewayUpstream; onClose: () => void }) {
  const [form] = Form.useForm<GatewayUpstreamInput>();
  const [dirty, setDirty] = useState(false);
  const confirm = useConfirm();
  const save = useAction(
    (v: GatewayUpstreamInput) => {
      const body: GatewayUpstreamInput = {
        alias: v.alias.trim(),
        name: v.name.trim(),
        baseUrl: v.baseUrl.trim(),
        timeoutMs: v.timeoutMs || 15000,
        healthCheckPath: (v.healthCheckPath ?? "").trim(),
        description: (v.description ?? "").trim(),
        enabled: v.enabled,
      };
      return item ? gatewayApi.updateUpstream(env, item.id, body) : gatewayApi.createUpstream(env, body);
    },
    { success: item ? RT.upstreams.saved : RT.upstreams.created, invalidate: [gatewayKeys.upstreams(env)], errorToast: false, onSuccess: onClose },
  );

  const handleFinish = (v: GatewayUpstreamInput) => {
    if (item) {
      void confirm({
        title: RT.upstreams.updateConfirmTitle(item.name),
        content: RT.upstreams.updateConfirmBody,
        okText: A.common.save,
        onOk: () => save.mutateAsync(v),
      });
      return;
    }
    save.mutate(v);
  };

  return (
    <FormDrawer open title={item ? RT.upstreams.edit(item.name) : RT.upstreams.create} onClose={onClose} onSubmit={() => form.submit()}
      submitting={save.isPending} submitText={item ? A.common.save : A.common.create} error={save.error ? errorText(save.error) : undefined} dirty={dirty}>
      <Form form={form} layout="vertical"
        initialValues={{
          alias: item?.alias ?? "",
          name: item?.name ?? "",
          baseUrl: item?.baseUrl ?? "",
          timeoutMs: item?.timeoutMs ?? 15000,
          healthCheckPath: item?.healthCheckPath ?? "",
          description: item?.description ?? "",
          enabled: item?.enabled ?? true,
        }}
        onFinish={handleFinish} onValuesChange={() => setDirty(true)}>
        <Form.Item name="alias" label={RT.upstreams.alias} extra={RT.upstreams.aliasHint} rules={[{ required: true, whitespace: true, message: RT.upstreams.aliasRequired }]}>
          <Input maxLength={64} disabled={!!item} spellCheck={false} />
        </Form.Item>
        <Form.Item name="name" label={RT.upstreams.name} rules={[{ required: true, whitespace: true, message: RT.upstreams.nameRequired }]}>
          <Input maxLength={150} autoFocus={!item} />
        </Form.Item>
        <Form.Item name="baseUrl" label={RT.upstreams.baseUrl} rules={[{ required: true, whitespace: true, message: RT.upstreams.baseUrlRequired }]}>
          <Input placeholder={RT.upstreams.baseUrlPlaceholder} maxLength={512} spellCheck={false} />
        </Form.Item>
        <Form.Item name="timeoutMs" label={RT.upstreams.timeoutMs} rules={[{ required: true }]}>
          <InputNumber min={100} max={300000} style={{ width: "100%" }} />
        </Form.Item>
        <Form.Item name="healthCheckPath" label={RT.upstreams.healthCheckPath}>
          <Input placeholder={RT.upstreams.healthPlaceholder} maxLength={256} spellCheck={false} />
        </Form.Item>
        <Form.Item name="description" label={RT.upstreams.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
        <Form.Item name="enabled" label={RT.upstreams.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
