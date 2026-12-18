// 集成配置 · 安全策略与运行保留分区（docs/design/页面设计.md 7.10）：出站白名单/脱敏词/审计保留>=180天、认证会话策略、运行参数与保留策略。
import { useEffect } from "react";
import { Button, Form, Input, InputNumber, Select, Switch, Tag } from "antd";
import { msg } from "@/i18n";
import { authKeys, usePermissions } from "@/lib/auth";
import { errorText, useAction } from "@/lib/query/action";
import {
  adminApi,
  adminKeys,
  useAuthPolicySettings,
  useIntegrationsStatus,
  useSystemSettingsAll,
  type AuthPolicySettings,
  type RetentionPolicy,
  type RuntimeSettings,
  type SiteSettings,
} from "../api";
import { parseLineList, TIMEZONE_OPTIONS } from "../util";
import s from "../admin.module.css";
import { FormActions, Notice, SectionTitle } from "@/foundation";

const tzLabel = (tz: string) => (Object.hasOwn(msg.release.schedules.timezones, tz) ? msg.release.schedules.timezones[tz]! : tz);

const I = msg.admin.integrations;
const C = msg.admin.common;

interface SecurityFormVals {
  outboundStrict: boolean;
  allowlistText: string;
  sensitiveWordsText: string;
  auditRetentionDays: number;
}

export function IntegrationsSecuritySection() {
  const posture = useIntegrationsStatus().data?.securityPosture;
  const perms = usePermissions(undefined);
  const canWriteSec = perms.has("system.integration:write");
  const canReadAuth = perms.has("system.user:read");
  const canWriteAuth = perms.has("system.user:write");

  const all = useSystemSettingsAll();
  const auth = useAuthPolicySettings(canReadAuth);
  const [secForm] = Form.useForm<SecurityFormVals>();
  const [authForm] = Form.useForm<AuthPolicySettings>();

  useEffect(() => {
    const sec = all.data?.security;
    if (!sec) return;
    secForm.setFieldsValue({
      outboundStrict: sec.outboundStrict,
      allowlistText: (sec.outboundAllowlist ?? []).join("\n"),
      sensitiveWordsText: (sec.sensitiveWords ?? []).join("\n"),
      auditRetentionDays: sec.auditRetentionDays || 180,
    });
  }, [all.data, secForm]);

  useEffect(() => {
    if (!auth.data) return;
    authForm.setFieldsValue(auth.data);
  }, [auth.data, authForm]);

  const saveSec = useAction(
    (v: SecurityFormVals) =>
      adminApi.saveSecuritySettings({
        outboundStrict: !!v.outboundStrict,
        outboundAllowlist: parseLineList(v.allowlistText ?? ""),
        sensitiveWords: parseLineList(v.sensitiveWordsText ?? ""),
        auditRetentionDays: v.auditRetentionDays || 180,
      }),
    {
      invalidate: [adminKeys.settingsAll, adminKeys.integrationsStatus],
      success: C.saved,
      form: secForm,
      fieldMap: { outboundAllowlist: "allowlistText", sensitiveWords: "sensitiveWordsText" },
      errorToast: false,
    },
  );

  const saveAuth = useAction((v: AuthPolicySettings) => adminApi.saveAuthPolicy(v), {
    invalidate: [adminKeys.authSettings],
    success: C.saved,
    form: authForm,
    errorToast: false,
  });

  return (
    <div className={s.section}>
      {posture && (
        <div className={s.formCard}>
          <SectionTitle>{I.security.baseline}</SectionTitle>
          <span className={s.muted}>{I.security.baselineDesc}</span>
          <div className={s.inlineRow}>
            {posture.sshPasswordExecDisabled && <Tag>{I.security.sshDisabled}</Tag>}
            {posture.operationLogParamsRedacted && <Tag>{I.security.logRedacted}</Tag>}
            <Tag>{posture.operationLogAESGCMEnabled ? I.security.aesEnabled : I.security.aesMissing}</Tag>
          </div>
        </div>
      )}
      <div className={s.formCard}>
        <SectionTitle>{I.security.outboundTitle}</SectionTitle>
        <Form form={secForm} layout="vertical" disabled={!canWriteSec} onFinish={(v) => saveSec.mutate(v)}>
          {!!saveSec.error && <Notice type="error">{errorText(saveSec.error)}</Notice>}
          <Form.Item name="outboundStrict" label={I.security.outboundStrict} valuePropName="checked" extra={I.security.outboundStrictHelp}>
            <Switch />
          </Form.Item>
          <Form.Item name="allowlistText" label={I.security.allowlist}>
            <Input.TextArea rows={4} placeholder={I.security.allowlistPlaceholder} />
          </Form.Item>
          <Form.Item name="sensitiveWordsText" label={I.security.sensitiveWords}>
            <Input.TextArea rows={4} />
          </Form.Item>
          <Form.Item name="auditRetentionDays" label={I.security.auditDays}>
            <InputNumber controls={false} min={180} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          {canWriteSec && (
            <FormActions>
              <Button type="primary" htmlType="submit" loading={saveSec.isPending}>
                {C.save}
              </Button>
            </FormActions>
          )}
        </Form>
      </div>

      {canReadAuth && (
        <>
          <div className={s.divider} />
          <div className={s.formCard}>
            <SectionTitle>{I.security.authTitle}</SectionTitle>
            <Form form={authForm} layout="vertical" disabled={!canWriteAuth} onFinish={(v) => saveAuth.mutate(v)}>
              {!!saveAuth.error && <Notice type="error">{errorText(saveAuth.error)}</Notice>}
              <Form.Item name="enforceAdminMfa" label={I.security.enforceMfa} valuePropName="checked">
                <Switch />
              </Form.Item>
              <Form.Item name="passwordExpiryDays" label={I.security.pwdExpiry}>
                <InputNumber controls={false} min={1} max={3650} style={{ width: "100%" }} />
              </Form.Item>
              <Form.Item name="passwordNoticeDays" label={I.security.pwdNotice}>
                <InputNumber controls={false} min={0} max={90} style={{ width: "100%" }} />
              </Form.Item>
              <Form.Item name="maxConcurrentSessions" label={I.security.maxSessions}>
                <InputNumber controls={false} min={1} max={50} style={{ width: "100%" }} />
              </Form.Item>
              <Form.Item name="idleTimeoutMinutes" label={I.security.idleTimeout}>
                <InputNumber controls={false} min={1} max={1440} style={{ width: "100%" }} />
              </Form.Item>
              <Form.Item name="absoluteTimeoutHours" label={I.security.absTimeout}>
                <InputNumber controls={false} min={1} max={168} style={{ width: "100%" }} />
              </Form.Item>
              {canWriteAuth && (
                <FormActions>
                  <Button type="primary" htmlType="submit" loading={saveAuth.isPending}>
                    {C.save}
                  </Button>
                </FormActions>
              )}
            </Form>
          </div>
        </>
      )}
    </div>
  );
}

export function IntegrationsRuntimeSection() {
  const perms = usePermissions(undefined);
  const canWrite = perms.has("system.integration:write");
  const all = useSystemSettingsAll();
  const [siteForm] = Form.useForm<Pick<SiteSettings, "name" | "timezone">>();
  const [rtForm] = Form.useForm<RuntimeSettings>();
  const [retForm] = Form.useForm<RetentionPolicy>();

  useEffect(() => {
    if (all.data?.site) {
      siteForm.setFieldsValue({
        name: all.data.site.name ?? "",
        timezone: all.data.site.timezone || "Asia/Shanghai",
      });
    }
    if (all.data?.runtime) rtForm.setFieldsValue(all.data.runtime);
    if (all.data?.retention) retForm.setFieldsValue(all.data.retention);
  }, [all.data, siteForm, rtForm, retForm]);

  const saveSite = useAction(
    (v: Pick<SiteSettings, "name" | "timezone">) =>
      adminApi.saveSiteSettings({
        name: (v.name ?? "").trim(),
        timezone: v.timezone || "Asia/Shanghai",
      }),
    {
      invalidate: [adminKeys.settingsAll, authKeys.bootstrap],
      success: C.saved,
      form: siteForm,
      errorToast: false,
    },
  );

  const saveRt = useAction(
    (v: RuntimeSettings) =>
      adminApi.saveRuntimeSettings({
        externalUrl: (v.externalUrl ?? "").trim(),
        parameterArchiveMonths: v.parameterArchiveMonths ?? 0,
        manualUpload: !!v.manualUpload,
        maintenanceTimezone: v.maintenanceTimezone || "Asia/Shanghai",
        operationLogDays: v.operationLogDays ?? 90,
      }),
    {
      invalidate: [adminKeys.settingsAll, adminKeys.integrationsStatus],
      success: C.saved,
      form: rtForm,
      errorToast: false,
    },
  );

  const saveRet = useAction((v: RetentionPolicy) => adminApi.saveRetentionPolicy(v), {
    invalidate: [adminKeys.settingsAll, adminKeys.integrationsStatus],
    success: C.saved,
    form: retForm,
    errorToast: false,
  });

  return (
    <div className={s.section}>
      <div className={s.formCard}>
        <SectionTitle>{I.runtime.siteTitle}</SectionTitle>
        <Form form={siteForm} layout="vertical" disabled={!canWrite} onFinish={(v) => saveSite.mutate(v)}>
          {!!saveSite.error && <Notice type="error">{errorText(saveSite.error)}</Notice>}
          <Form.Item name="name" label={I.runtime.siteName} rules={[{ required: true }]}>
            <Input placeholder={I.runtime.siteNamePlaceholder} />
          </Form.Item>
          <Form.Item name="timezone" label={I.runtime.siteTimezone} extra={I.runtime.siteTimezoneHelp} rules={[{ required: true }]}>
            <Select showSearch options={TIMEZONE_OPTIONS.map((tz) => ({ value: tz, label: tzLabel(tz) }))} />
          </Form.Item>
          {canWrite && (
            <FormActions>
              <Button type="primary" htmlType="submit" loading={saveSite.isPending}>
                {C.save}
              </Button>
            </FormActions>
          )}
        </Form>
      </div>

      <div className={s.divider} />

      <div className={s.formCard}>
        <SectionTitle>{I.runtime.runtimeTitle}</SectionTitle>
        <Form form={rtForm} layout="vertical" disabled={!canWrite} onFinish={(v) => saveRt.mutate(v)}>
          {!!saveRt.error && <Notice type="error">{errorText(saveRt.error)}</Notice>}
          <Form.Item name="externalUrl" label={I.runtime.externalUrl}>
            <Input placeholder={I.runtime.externalUrlPlaceholder} />
          </Form.Item>
          <Form.Item name="manualUpload" label={I.runtime.manualUpload} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item name="parameterArchiveMonths" label={I.runtime.paramArchive}>
            <InputNumber controls={false} min={0} max={1200} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="maintenanceTimezone" label={I.runtime.timezone}>
            <Select showSearch options={TIMEZONE_OPTIONS.map((tz) => ({ value: tz, label: tzLabel(tz) }))} />
          </Form.Item>
          <Form.Item name="operationLogDays" label={I.runtime.opLogDays}>
            <InputNumber controls={false} min={0} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          {canWrite && (
            <FormActions>
              <Button type="primary" htmlType="submit" loading={saveRt.isPending}>
                {C.save}
              </Button>
            </FormActions>
          )}
        </Form>
      </div>

      <div className={s.divider} />

      <div className={s.formCard}>
        <SectionTitle>{I.runtime.retentionTitle}</SectionTitle>
        <Form form={retForm} layout="vertical" disabled={!canWrite} onFinish={(v) => saveRet.mutate(v)}>
          {!!saveRet.error && <Notice type="error">{errorText(saveRet.error)}</Notice>}
          <Form.Item name="auditRetentionDays" label={I.runtime.auditDays}>
            <InputNumber controls={false} min={180} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="executionLogDays" label={I.runtime.execDays}>
            <InputNumber controls={false} min={1} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="gatewayCallDays" label={I.runtime.gatewayDays}>
            <InputNumber controls={false} min={1} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="checkRunDays" label={I.runtime.checkDays}>
            <InputNumber controls={false} min={1} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="webhookDeliveryDays" label={I.runtime.webhookDays}>
            <InputNumber controls={false} min={1} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="inventorySnapshotDays" label={I.runtime.snapshotDays}>
            <InputNumber controls={false} min={1} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="notificationDays" label={I.runtime.notifDays}>
            <InputNumber controls={false} min={1} max={36500} style={{ width: "100%" }} />
          </Form.Item>
          <Form.Item name="manualUploadTimeoutHours" label={I.runtime.uploadTimeout}>
            <InputNumber controls={false} min={1} max={8760} style={{ width: "100%" }} />
          </Form.Item>
          {canWrite && (
            <FormActions>
              <Button type="primary" htmlType="submit" loading={saveRet.isPending}>
                {C.save}
              </Button>
            </FormActions>
          )}
        </Form>
      </div>
    </div>
  );
}
