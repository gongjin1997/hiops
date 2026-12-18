// 集成配置 · 对象存储、镜像仓库与交付存储分区（docs/design/页面设计.md 7.10、R1）。
import { useEffect, useState } from "react";
import { Button, Collapse, Form, Input, InputNumber, Select, Switch } from "antd";
import { msg } from "@/i18n";
import { usePermissions } from "@/lib/auth";
import { errorText, useAction } from "@/lib/query/action";
import {
  adminApi,
  adminKeys,
  usePlatformIntegrations,
  type IntegrationTestResult,
  type IntegrationView,
} from "../api";
import { ObjectStores } from "../fileStores/ObjectStores";
import { parseLineList } from "../util";
import s from "../admin.module.css";
import { FormActions, Notice, SectionTitle, Status } from "@/foundation";

const I = msg.admin.integrations;
const ST = msg.admin.env.storage;
const R = msg.admin.env.registry;
const C = msg.admin.common;

/** 启用后才必填：关着的连接什么都可以不填，打开后连接地址、桶名这些缺一个都连不上。 */
const requiredWhen = (on: boolean, label: string) => [{ required: on, message: msg.common.fieldRequired(label) }];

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
      <ObjectStores />
      <div className={s.divider} />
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
  const enabled = !!Form.useWatch("enabled", form);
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
      form,
      fieldMap: {
        "config.endpoint": "endpoint",
        "config.bucket": "bucket",
        "config.region": "region",
        "config.signatureVersion": "signatureVersion",
        "config.sources": "sourcesText",
        credentials: "accessKey",
      },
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
      <SectionTitle extra={item && <Status domain="integration" value={item.status} />}>{title}</SectionTitle>
      <span className={s.muted}>{desc}</span>
      {testRes && (
        <Notice type={testRes.ok ? "success" : "error"}>
          {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
        </Notice>
      )}
      {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
      <Form form={form} layout="vertical" disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="endpoint" label={ST.endpoint} rules={requiredWhen(enabled, ST.endpoint)}>
          <Input placeholder={ST.endpointPlaceholder} />
        </Form.Item>
        <Form.Item name="bucket" label={ST.bucket} rules={requiredWhen(enabled, ST.bucket)}>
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
        <Form.Item name="accessKey" label={ST.accessKey} extra={item?.hasCredentials ? C.secretHint : undefined} rules={requiredWhen(enabled && !item?.hasCredentials, ST.accessKey)}>
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item name="secretKey" label={ST.secretKey} extra={item?.hasCredentials ? C.secretHint : undefined} rules={requiredWhen(enabled && !item?.hasCredentials, ST.secretKey)}>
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
          <FormActions>
            {item?.configured && (
              <Button loading={test.isPending} onClick={() => test.mutate()}>
                {C.test}
              </Button>
            )}
            <Button type="primary" htmlType="submit" loading={save.isPending}>
              {C.save}
            </Button>
          </FormActions>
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
  const enabled = !!Form.useWatch("enabled", form);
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
      form,
      fieldMap: {
        "config.url": "url",
        "config.namespace": "namespace",
        "config.tokenRealm": "tokenRealm",
        "config.mode": "mode",
        "config.caCertPem": "caCertPem",
        credentials: mode === "bearer" ? "token" : "password",
      },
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
        <SectionTitle extra={item && <Status domain="integration" value={item.status} />}>{I.registry.title}</SectionTitle>
        <span className={s.muted}>{I.registry.desc}</span>
        {testRes && (
          <Notice type={testRes.ok ? "success" : "error"}>
            {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
          </Notice>
        )}
        {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
        <Form form={form} layout="vertical" disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item name="url" label={R.url} rules={requiredWhen(enabled, R.url)}>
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
            <FormActions>
              {item?.configured && (
                <Button loading={test.isPending} onClick={() => test.mutate()}>
                  {C.test}
                </Button>
              )}
              <Button type="primary" htmlType="submit" loading={save.isPending}>
                {C.save}
              </Button>
            </FormActions>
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
  const enabled = !!Form.useWatch("enabled", form);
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
      form,
      fieldMap: (f) => (f.startsWith("config.") ? f.slice("config.".length) : undefined),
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
        <SectionTitle extra={item && <Status domain="integration" value={item.status} />}>{I.delivery.title}</SectionTitle>
        <span className={s.muted}>{I.delivery.desc}</span>
        {testRes && (
          <Notice type={testRes.ok ? "success" : "error"}>
            {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
          </Notice>
        )}
        {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
        <Form form={form} layout="vertical" disabled={!canWrite} onFinish={(v) => save.mutate(v)}>
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
          <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item name="sourceBucket" label={I.delivery.sourceBucket} rules={requiredWhen(enabled, I.delivery.sourceBucket)}>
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
            <InputNumber controls={false} min={0} max={3650} style={{ width: "100%" }} />
          </Form.Item>
          {canWrite && (
            <FormActions>
              {item?.configured && (
                <Button loading={test.isPending} onClick={() => test.mutate()}>
                  {C.test}
                </Button>
              )}
              <Button type="primary" htmlType="submit" loading={save.isPending}>
                {C.save}
              </Button>
            </FormActions>
          )}
        </Form>
      </div>
    </div>
  );
}
