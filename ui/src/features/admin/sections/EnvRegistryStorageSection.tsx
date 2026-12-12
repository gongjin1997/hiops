// 环境详情 · 镜像仓库、对象存储与数据库连接分区（DESIGN.md 7.7、F09、D26）。
import { useEffect, useState } from "react";
import { Button, Collapse, Form, Input, Select, Switch } from "antd";
import { msg } from "@/i18n";
import { Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { EmptyState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { errorText, useAction } from "@/lib/query/action";
import {
  adminApi,
  adminKeys,
  useEnvIntegration,
  useEnvRegistry,
  type IntegrationTestResult,
  type RegistrySettingsInput,
} from "../api";
import { integrationTone } from "../util";
import s from "../admin.module.css";

const R = msg.admin.env.registry;
const ST = msg.admin.env.storage;
const DB = msg.admin.env.database;
const C = msg.admin.common;

interface RegistryFormVals {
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

export function EnvRegistrySection({ envId }: { envId: string }) {
  const perms = usePermissions(envId);
  const canWrite = perms.has("env.settings:write") || perms.has("system.environment:write");
  const reg = useEnvRegistry(envId);
  const [form] = Form.useForm<RegistryFormVals>();
  const mode = Form.useWatch("mode", form) ?? "anonymous";

  useEffect(() => {
    if (!reg.data) return;
    form.setFieldsValue({
      url: reg.data.url || "",
      namespace: reg.data.namespace || "",
      tokenRealm: reg.data.tokenRealm || "",
      mode: reg.data.mode && reg.data.mode in R.modes ? reg.data.mode : "anonymous",
      username: "",
      password: "",
      token: "",
      caCertPem: reg.data.caCertPem || "",
      allowInsecureHttp: !!reg.data.allowInsecureHttp,
    });
  }, [reg.data, form]);

  const save = useAction(
    (vals: RegistryFormVals) => {
      const payload: RegistrySettingsInput = {
        url: vals.url.trim(),
        namespace: vals.namespace.trim(),
        tokenRealm: vals.tokenRealm.trim(),
        mode: vals.mode,
        caCertPem: (vals.caCertPem ?? "").trim(),
        allowInsecureHttp: !!vals.allowInsecureHttp,
        revision: reg.data?.source === "environment" ? reg.data.revision : 0,
      };
      if (vals.mode === "basic" && (vals.username?.trim() || vals.password)) {
        payload.credentials = { username: vals.username?.trim(), password: vals.password };
      } else if (vals.mode === "bearer" && vals.token?.trim()) {
        payload.credentials = { token: vals.token.trim() };
      }
      return adminApi.saveEnvRegistry(envId, payload);
    },
    {
      invalidate: [adminKeys.envRegistry(envId)],
      success: R.saved,
      errorToast: false,
    },
  );

  return (
    <div className={s.section}>
      <div className={s.sectionHead}>
        <h3 className={s.sectionTitle}>{R.title}</h3>
        {reg.data && (
          <div className={s.inlineRow}>
            <Tag outline>{C.sourceTag(R.sourceLabel, C.sourceLabels[reg.data.source] ?? reg.data.source)}</Tag>
            {reg.data.hasCredentials && <Tag>{C.configured}</Tag>}
          </div>
        )}
      </div>
      <Form
        form={form}
        layout="vertical"
        requiredMark="optional"
        disabled={!canWrite}
        className={s.formCard}
        onFinish={(v) => save.mutate(v)}
      >
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="url" label={R.url} rules={[{ required: true, message: R.urlRequired }]}>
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
            <Form.Item name="username" label={R.username} extra={reg.data?.hasCredentials ? C.secretHint : undefined}>
              <Input autoComplete="off" />
            </Form.Item>
            <Form.Item name="password" label={R.password} extra={reg.data?.hasCredentials ? C.secretHint : undefined}>
              <Input.Password autoComplete="new-password" />
            </Form.Item>
          </>
        )}
        {mode === "bearer" && (
          <Form.Item name="token" label={R.token} extra={reg.data?.hasCredentials ? C.secretHint : undefined}>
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
          </div>
        )}
      </Form>
    </div>
  );
}

interface StorageFormVals {
  enabled: boolean;
  endpoint: string;
  bucket: string;
  region: string;
  signatureVersion: string;
  accessKey: string;
  secretKey: string;
}

export function EnvStorageSection({ envId }: { envId: string }) {
  const perms = usePermissions(envId);
  const confirm = useConfirm();
  const canWrite = perms.has("env.settings:write") || perms.has("system.environment:write");
  const integ = useEnvIntegration(envId, "object_store");
  const [form] = Form.useForm<StorageFormVals>();
  const [testRes, setTestRes] = useState<IntegrationTestResult | null>(null);

  useEffect(() => {
    if (!integ.data) return;
    const cfg = integ.data.config ?? {};
    form.setFieldsValue({
      enabled: integ.data.enabled || integ.data.source !== "environment",
      endpoint: String(cfg.endpoint ?? ""),
      bucket: String(cfg.bucket ?? ""),
      region: String(cfg.region ?? ""),
      signatureVersion: String(cfg.signatureVersion || "v4"),
      accessKey: "",
      secretKey: "",
    });
  }, [integ.data, form]);

  const save = useAction(
    (vals: StorageFormVals) => {
      const credentials =
        vals.accessKey.trim() || vals.secretKey.trim()
          ? { accessKey: vals.accessKey.trim(), secretKey: vals.secretKey.trim() }
          : undefined;
      return adminApi.saveEnvIntegration(envId, "object_store", {
        enabled: vals.enabled,
        config: {
          endpoint: vals.endpoint.trim(),
          bucket: vals.bucket.trim(),
          region: vals.region.trim(),
          signatureVersion: vals.signatureVersion || "v4",
        },
        credentials,
      });
    },
    {
      invalidate: [adminKeys.envIntegration(envId, "object_store")],
      success: ST.saved,
      errorToast: false,
      onSuccess: () => setTestRes(null),
    },
  );

  const test = useAction(() => adminApi.testEnvIntegration(envId, "object_store"), {
    invalidate: [adminKeys.envIntegration(envId, "object_store")],
    errorToast: false,
    onSuccess: (res) => setTestRes(res),
  });

  const reset = useAction(() => adminApi.deleteEnvIntegration(envId, "object_store"), {
    invalidate: [adminKeys.envIntegration(envId, "object_store")],
    success: C.deleted,
    onSuccess: () => setTestRes(null),
  });

  const data = integ.data;

  return (
    <div className={s.section}>
      <div className={s.sectionHead}>
        <h3 className={s.sectionTitle}>{ST.title}</h3>
        {data && (
          <div className={s.inlineRow}>
            <StatusDot tone={integrationTone(data.status)}>{C.statusLabels[data.status] ?? data.statusLabel}</StatusDot>
            <Tag outline>{C.sourceLabels[data.source] ?? data.source}</Tag>
          </div>
        )}
      </div>
      {data && (
        <Descriptions
          columns={3}
          items={[
            { label: C.lastTestedAt, value: <Time value={data.lastTestedAt} /> },
            { label: C.lastTestMessage, value: data.lastTestMessage },
            { label: C.updatedAt, value: <Time value={data.updatedAt} /> },
          ]}
        />
      )}
      <Notice type="info">{ST.cacheNote}</Notice>
      {testRes && (
        <Notice type={testRes.ok ? "success" : "error"}>
          {C.testResultLine(testRes.ok, testRes.message, testRes.latencyMs)}
        </Notice>
      )}
      {!!test.error && <Notice type="error">{errorText(test.error)}</Notice>}
      <Form
        form={form}
        layout="vertical"
        requiredMark="optional"
        disabled={!canWrite}
        className={s.formCard}
        onFinish={(v) => save.mutate(v)}
      >
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="endpoint" label={ST.endpoint} rules={[{ required: true, message: ST.endpointRequired }]}>
          <Input placeholder={ST.endpointPlaceholder} />
        </Form.Item>
        <Form.Item name="bucket" label={ST.bucket} rules={[{ required: true, message: ST.bucketRequired }]}>
          <Input placeholder={ST.bucketPlaceholder} />
        </Form.Item>
        <Form.Item name="region" label={ST.region}>
          <Input placeholder={ST.regionPlaceholder} />
        </Form.Item>
        <Form.Item name="accessKey" label={ST.accessKey} extra={data?.hasCredentials ? C.secretHint : undefined}>
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item name="secretKey" label={ST.secretKey} extra={data?.hasCredentials ? C.secretHint : undefined}>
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
            {data?.source === "environment" && (
              <>
                <Button loading={test.isPending} onClick={() => test.mutate()}>
                  {C.test}
                </Button>
                <Button
                  danger
                  loading={reset.isPending}
                  onClick={() =>
                    void confirm({
                      title: C.resetOverride,
                      content: C.resetOverrideConfirm,
                      okText: C.resetOverride,
                      danger: true,
                      onOk: () => reset.mutateAsync(),
                    })
                  }
                >
                  {C.resetOverride}
                </Button>
              </>
            )}
          </div>
        )}
      </Form>
    </div>
  );
}

export function EnvDatabaseSection() {
  return (
    <div className={s.section}>
      <h3 className={s.sectionTitle}>{DB.title}</h3>
      <EmptyState title={DB.pendingTitle} description={DB.pendingDesc} />
    </div>
  );
}
