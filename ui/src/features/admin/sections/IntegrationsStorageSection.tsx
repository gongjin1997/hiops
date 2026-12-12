// 集成配置 · 状态总览、对象存储、镜像仓库与交付存储分区（DESIGN.md 7.10、R1）。
import { useEffect, useState } from "react";
import { Button, Collapse, Form, Input, InputNumber, Select, Switch } from "antd";
import { msg } from "@/i18n";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { StatusDot, Tag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { errorText, useAction } from "@/lib/query/action";
import {
  adminApi,
  adminKeys,
  useIntegrationsStatus,
  usePlatformIntegrations,
  type IntegrationTestResult,
  type IntegrationView,
} from "../api";
import { integrationTone, parseLineList } from "../util";
import s from "../admin.module.css";

const I = msg.admin.integrations;
const ST = msg.admin.env.storage;
const R = msg.admin.env.registry;
const C = msg.admin.common;

interface OverviewRow {
  key: string;
  name: string;
  status: string;
  statusLabel: string;
  hasCredentials?: boolean;
  lastTestedAt?: string | null;
  lastTestMessage?: string;
}

export function IntegrationsOverviewSection() {
  const status = useIntegrationsStatus();
  const data = status.data;
  const rows: OverviewRow[] = data
    ? Object.values(data.integrations).map((it) => ({
        key: it.key,
        name: it.name,
        status: it.status,
        statusLabel: it.statusLabel,
        hasCredentials: it.hasCredentials,
        lastTestedAt: it.lastTestedAt,
        lastTestMessage: it.lastTestMessage,
      }))
    : [];

  const columns: Column<OverviewRow>[] = [
    { key: "name", title: I.overview.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    {
      key: "status",
      title: I.overview.cols.status,
      width: 176,
      render: (_, r) => <StatusDot tone={integrationTone(r.status)}>{C.statusLabels[r.status] ?? r.statusLabel}</StatusDot>,
    },
    {
      key: "creds",
      title: I.overview.cols.creds,
      width: 100,
      render: (_, r) => (r.hasCredentials ? <Tag>{C.configured}</Tag> : msg.common.empty),
    },
    { key: "tested", title: I.overview.cols.lastTest, width: 176, render: (_, r) => <Time value={r.lastTestedAt} /> },
    { key: "msg", title: I.overview.cols.message, render: (_, r) => r.lastTestMessage || msg.common.empty },
  ];

  return (
    <div className={s.section}>
      <div className={s.sectionHead}>
        <h3 className={s.sectionTitle}>{I.tabs.overview}</h3>
        <Button loading={status.isFetching} onClick={() => void status.refetch()}>
          {C.refresh}
        </Button>
      </div>
      {data && (
        <Descriptions
          columns={2}
          items={[
            { label: I.overview.schemaVersion, value: `V${data.schemaVersion}` },
            {
              label: I.overview.outboundMode,
              value: data.outboundSecurity.strictMode ? I.overview.strictOn : I.overview.strictOff,
            },
            {
              label: I.overview.securityPosture,
              span: 2,
              value: (
                <div className={s.inlineRow}>
                  {data.securityPosture.sshPasswordExecDisabled && <Tag>{I.overview.sshDisabled}</Tag>}
                  {data.securityPosture.operationLogParamsRedacted && <Tag>{I.overview.logRedacted}</Tag>}
                  <Tag>{data.securityPosture.operationLogAESGCMEnabled ? I.overview.aesEnabled : I.overview.aesMissing}</Tag>
                  <Tag outline>{I.overview.allowlistCount(data.outboundSecurity.allowlist.length)}</Tag>
                </div>
              ),
            },
          ]}
        />
      )}
      <DataTable<OverviewRow>
        inset
        noFoot
        rowKey={(r) => r.key}
        columns={columns}
        data={rows}
        query={status}
        empty={{ title: I.tabs.overview }}
      />
    </div>
  );
}

interface StorageFormVals {
  enabled: boolean;
  endpoint: string;
  bucket: string;
  region: string;
  signatureVersion: string;
  sourcesText?: string;
  accessKey: string;
  secretKey: string;
}

export function IntegrationsStorageSection() {
  const list = usePlatformIntegrations();
  const defaultItem = list.data?.items.find((x) => x.kind === "object_store");
  const swItem = list.data?.items.find((x) => x.kind === "software_object_store");

  return (
    <div className={s.section}>
      <ObjectStoreEditor
        kind="object_store"
        title={I.storage.defaultTitle}
        desc={I.storage.defaultDesc}
        item={defaultItem}
        withSources={false}
      />
      <div className={s.divider} />
      <ObjectStoreEditor
        kind="software_object_store"
        title={I.storage.softwareTitle}
        desc={I.storage.softwareDesc}
        item={swItem}
        withSources
      />
    </div>
  );
}

function ObjectStoreEditor({
  kind,
  title,
  desc,
  item,
  withSources,
}: {
  kind: "object_store" | "software_object_store";
  title: string;
  desc: string;
  item?: IntegrationView;
  withSources: boolean;
}) {
  const perms = usePermissions(undefined);
  const canWrite = perms.has("system.integration:write");
  const [form] = Form.useForm<StorageFormVals>();
  const [testRes, setTestRes] = useState<IntegrationTestResult | null>(null);

  useEffect(() => {
    if (!item) return;
    const cfg = item.config ?? {};
    const srcs = Array.isArray(cfg.sources) ? (cfg.sources as string[]).join("\n") : "";
    form.setFieldsValue({
      enabled: item.enabled,
      endpoint: String(cfg.endpoint ?? ""),
      bucket: String(cfg.bucket ?? ""),
      region: String(cfg.region ?? ""),
      signatureVersion: String(cfg.signatureVersion || "v4"),
      sourcesText: srcs,
      accessKey: "",
      secretKey: "",
    });
  }, [item, form]);

  const save = useAction(
    (vals: StorageFormVals) => {
      const config: Record<string, unknown> = {
        endpoint: vals.endpoint.trim(),
        bucket: vals.bucket.trim(),
        region: vals.region.trim(),
        signatureVersion: vals.signatureVersion || "v4",
      };
      if (withSources) {
        const list = parseLineList(vals.sourcesText ?? "");
        if (list.length > 0) config.sources = list;
      }
      const credentials =
        vals.accessKey.trim() || vals.secretKey.trim()
          ? { accessKey: vals.accessKey.trim(), secretKey: vals.secretKey.trim() }
          : undefined;
      return adminApi.savePlatformIntegration(kind, { enabled: vals.enabled, config, credentials });
    },
    {
      invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
      success: ST.saved,
      errorToast: false,
      onSuccess: () => setTestRes(null),
    },
  );

  const test = useAction(() => adminApi.testPlatformIntegration(kind), {
    invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
    errorToast: false,
    onSuccess: (res) => setTestRes(res),
  });

  return (
    <div className={s.formCard}>
      <div className={s.sectionHead}>
        <h3 className={s.sectionTitle}>{title}</h3>
        {item && <StatusDot tone={integrationTone(item.status)}>{C.statusLabels[item.status] ?? item.statusLabel}</StatusDot>}
      </div>
      <span className={s.muted}>{desc}</span>
      {testRes && (
        <Notice type={testRes.ok ? "success" : "error"}>
          {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
        </Notice>
      )}
      {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
      <Form form={form} layout="vertical" requiredMark="optional" disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="endpoint" label={ST.endpoint}>
          <Input placeholder={ST.endpointPlaceholder} />
        </Form.Item>
        <Form.Item name="bucket" label={ST.bucket}>
          <Input placeholder={ST.bucketPlaceholder} />
        </Form.Item>
        <Form.Item name="region" label={ST.region}>
          <Input placeholder={ST.regionPlaceholder} />
        </Form.Item>
        {withSources && (
          <Form.Item name="sourcesText" label={I.storage.sources}>
            <Input.TextArea rows={2} />
          </Form.Item>
        )}
        <Form.Item name="accessKey" label={ST.accessKey} extra={item?.hasCredentials ? C.secretHint : undefined}>
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item name="secretKey" label={ST.secretKey} extra={item?.hasCredentials ? C.secretHint : undefined}>
          <Input.Password autoComplete="new-password" />
        </Form.Item>
        <Collapse
          ghost
          items={[
            {
              key: "adv",
              label: C.advanced,
              children: (
                <Form.Item name="signatureVersion" label={ST.signatureVersion} extra={ST.sigHint}>
                  <Select
                    options={[
                      { value: "v4", label: ST.sigV4 },
                      { value: "v2", label: ST.sigV2 },
                    ]}
                  />
                </Form.Item>
              ),
            },
          ]}
        />
        {canWrite && (
          <div className={s.inlineRow}>
            <Button type="primary" htmlType="submit" loading={save.isPending}>
              {C.save}
            </Button>
            {item?.configured && (
              <Button loading={test.isPending} onClick={() => test.mutate()}>
                {C.test}
              </Button>
            )}
          </div>
        )}
      </Form>
    </div>
  );
}

interface RegistryFormVals {
  enabled: boolean;
  url: string;
  namespace: string;
  tokenRealm: string;
  mode: string;
  username?: string;
  password?: string;
  token?: string;
  caCertPem?: string;
  allowInsecureHttp?: boolean;
}

export function IntegrationsRegistrySection() {
  const perms = usePermissions(undefined);
  const canWrite = perms.has("system.integration:write");
  const list = usePlatformIntegrations();
  const item = list.data?.items.find((x) => x.kind === "oci_registry");
  const [form] = Form.useForm<RegistryFormVals>();
  const mode = Form.useWatch("mode", form) ?? "anonymous";
  const [testRes, setTestRes] = useState<IntegrationTestResult | null>(null);

  useEffect(() => {
    if (!item) return;
    const cfg = item.config ?? {};
    const m = String(cfg.mode ?? "anonymous");
    form.setFieldsValue({
      enabled: item.enabled,
      url: String(cfg.url ?? ""),
      namespace: String(cfg.namespace ?? ""),
      tokenRealm: String(cfg.tokenRealm ?? ""),
      mode: m in R.modes ? m : "anonymous",
      caCertPem: String(cfg.caCertPem ?? ""),
      allowInsecureHttp: Boolean(cfg.allowInsecureHttp),
      username: "",
      password: "",
      token: "",
    });
  }, [item, form]);

  const save = useAction(
    (vals: RegistryFormVals) => {
      let credentials: Record<string, unknown> | undefined;
      if (vals.mode === "basic" && (vals.username?.trim() || vals.password)) {
        credentials = { username: vals.username?.trim(), password: vals.password };
      } else if (vals.mode === "bearer" && vals.token?.trim()) {
        credentials = { token: vals.token.trim() };
      }
      return adminApi.savePlatformIntegration("oci_registry", {
        enabled: vals.enabled,
        config: {
          url: vals.url.trim(),
          namespace: vals.namespace.trim(),
          tokenRealm: vals.tokenRealm.trim(),
          mode: vals.mode,
          caCertPem: (vals.caCertPem ?? "").trim(),
          allowInsecureHttp: !!vals.allowInsecureHttp,
        },
        credentials,
      });
    },
    {
      invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
      success: R.saved,
      errorToast: false,
      onSuccess: () => setTestRes(null),
    },
  );

  const test = useAction(() => adminApi.testPlatformIntegration("oci_registry"), {
    invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
    errorToast: false,
    onSuccess: (res) => setTestRes(res),
  });

  return (
    <div className={s.section}>
      <div className={s.formCard}>
        <div className={s.sectionHead}>
          <h3 className={s.sectionTitle}>{I.registry.title}</h3>
          {item && <StatusDot tone={integrationTone(item.status)}>{C.statusLabels[item.status] ?? item.statusLabel}</StatusDot>}
        </div>
        <span className={s.muted}>{I.registry.desc}</span>
        {testRes && (
          <Notice type={testRes.ok ? "success" : "error"}>
            {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
          </Notice>
        )}
        {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
        <Form form={form} layout="vertical" requiredMark="optional" disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item name="url" label={R.url}>
            <Input placeholder={R.urlPlaceholder} />
          </Form.Item>
          <Form.Item name="namespace" label={R.namespace}>
            <Input placeholder={R.namespacePlaceholder} />
          </Form.Item>
          <Form.Item name="tokenRealm" label={R.tokenRealm}>
            <Input placeholder={R.tokenRealmPlaceholder} />
          </Form.Item>
          <Form.Item name="mode" label={R.mode} extra={R.credHint}>
            <Select options={Object.entries(R.modes).map(([value, label]) => ({ value, label }))} />
          </Form.Item>
          {mode === "basic" && (
            <>
              <Form.Item name="username" label={R.username} extra={item?.hasCredentials ? C.secretHint : undefined}>
                <Input autoComplete="off" />
              </Form.Item>
              <Form.Item name="password" label={R.password} extra={item?.hasCredentials ? C.secretHint : undefined}>
                <Input.Password autoComplete="new-password" />
              </Form.Item>
            </>
          )}
          {mode === "bearer" && (
            <Form.Item name="token" label={R.token} extra={item?.hasCredentials ? C.secretHint : undefined}>
              <Input.Password autoComplete="new-password" />
            </Form.Item>
          )}
          <Form.Item name="caCertPem" label={R.caCert}>
            <Input.TextArea rows={3} placeholder={R.caCertPlaceholder} />
          </Form.Item>
          <Form.Item name="allowInsecureHttp" label={R.allowHttp} valuePropName="checked" extra={R.allowHttpHelp}>
            <Switch />
          </Form.Item>
          {canWrite && (
            <div className={s.inlineRow}>
              <Button type="primary" htmlType="submit" loading={save.isPending}>
                {C.save}
              </Button>
              {item?.configured && (
                <Button loading={test.isPending} onClick={() => test.mutate()}>
                  {C.test}
                </Button>
              )}
            </div>
          )}
        </Form>
      </div>
    </div>
  );
}

interface DeliveryFormVals {
  enabled: boolean;
  sourceBucket: string;
  templateTargetBucket: string;
  templateTargetDir: string;
  parameterSourceId: string;
  importPathKeyword: string;
  importDayCount: number;
}

export function IntegrationsDeliverySection() {
  const perms = usePermissions(undefined);
  const canWrite = perms.has("system.integration:write");
  const list = usePlatformIntegrations();
  const item = list.data?.items.find((x) => x.kind === "delivery_storage");
  const [form] = Form.useForm<DeliveryFormVals>();
  const [testRes, setTestRes] = useState<IntegrationTestResult | null>(null);

  useEffect(() => {
    if (!item) return;
    const cfg = item.config ?? {};
    form.setFieldsValue({
      enabled: item.enabled,
      sourceBucket: String(cfg.sourceBucket ?? ""),
      templateTargetBucket: String(cfg.templateTargetBucket ?? ""),
      templateTargetDir: String(cfg.templateTargetDir ?? ""),
      parameterSourceId: String(cfg.parameterSourceId ?? ""),
      importPathKeyword: String(cfg.importPathKeyword ?? ""),
      importDayCount: Number(cfg.importDayCount ?? 0) || 0,
    });
  }, [item, form]);

  const save = useAction(
    (vals: DeliveryFormVals) =>
      adminApi.savePlatformIntegration("delivery_storage", {
        enabled: vals.enabled,
        config: {
          sourceBucket: vals.sourceBucket.trim(),
          templateTargetBucket: vals.templateTargetBucket.trim(),
          templateTargetDir: vals.templateTargetDir.trim(),
          parameterSourceId: vals.parameterSourceId.trim(),
          importPathKeyword: vals.importPathKeyword.trim(),
          importDayCount: vals.importDayCount || 0,
        },
      }),
    {
      invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
      success: C.saved,
      errorToast: false,
      onSuccess: () => setTestRes(null),
    },
  );

  const test = useAction(() => adminApi.testPlatformIntegration("delivery_storage"), {
    invalidate: [adminKeys.integrationsList, adminKeys.integrationsStatus],
    errorToast: false,
    onSuccess: (res) => setTestRes(res),
  });

  return (
    <div className={s.section}>
      <div className={s.formCard}>
        <div className={s.sectionHead}>
          <h3 className={s.sectionTitle}>{I.delivery.title}</h3>
          {item && <StatusDot tone={integrationTone(item.status)}>{C.statusLabels[item.status] ?? item.statusLabel}</StatusDot>}
        </div>
        <span className={s.muted}>{I.delivery.desc}</span>
        {testRes && (
          <Notice type={testRes.ok ? "success" : "error"}>
            {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
          </Notice>
        )}
        {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
        <Form form={form} layout="vertical" requiredMark="optional" disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item name="sourceBucket" label={I.delivery.sourceBucket}>
            <Input />
          </Form.Item>
          <Form.Item name="templateTargetBucket" label={I.delivery.templateTargetBucket}>
            <Input />
          </Form.Item>
          <Form.Item name="templateTargetDir" label={I.delivery.templateTargetDir}>
            <Input />
          </Form.Item>
          <Form.Item name="parameterSourceId" label={I.delivery.parameterSourceId}>
            <Input />
          </Form.Item>
          <Form.Item name="importPathKeyword" label={I.delivery.importPathKeyword}>
            <Input />
          </Form.Item>
          <Form.Item name="importDayCount" label={I.delivery.importDayCount}>
            <InputNumber min={0} max={3650} style={{ width: "100%" }} />
          </Form.Item>
          {canWrite && (
            <div className={s.inlineRow}>
              <Button type="primary" htmlType="submit" loading={save.isPending}>
                {C.save}
              </Button>
              {item?.configured && (
                <Button loading={test.isPending} onClick={() => test.mutate()}>
                  {C.test}
                </Button>
              )}
            </div>
          )}
        </Form>
      </div>
    </div>
  );
}
