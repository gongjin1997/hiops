// 环境详情 · 接口调用规则、容器集群与交付文件分区（DESIGN.md 7.7、D1、R1、R2）。
import { useEffect, useState } from "react";
import { Button, Form, Input, InputNumber, Radio, Select, Skeleton, Switch } from "antd";
import { Folder, Plus, Upload } from "lucide-react";
import { msg } from "@/i18n";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { RowAction } from "@/components/IconButton/IconButton";
import { CardScroll } from "@/components/Card/Card";
import { ErrorState, ForbiddenState } from "@/components/States/States";
import { isApiError } from "@/lib/request/errors";
import { cluster as KC } from "../integrationMessages.json";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormActions, FormDrawer, FormModal, useUnsavedGuard } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useNavigation, usePermissions } from "@/lib/auth";
import { errorText, useAction } from "@/lib/query/action";
import {
  adminApi,
  adminKeys,
  deliveryFileDownloadUrl,
  useEnvApiCallRules,
  useEnvDeliveryFiles,
  type useEnvIntegration,
  type APICallRule,
  type APICallRuleInput,
  type DeliveryFileEntry,
  type IntegrationView,
} from "../api";
import { formatBytes, integrationTone } from "../util";
import s from "../admin.module.css";

const A = msg.admin.env.apicall;
const K = msg.admin.env.k8s;
const F = msg.admin.env.files;
const C = msg.admin.common;

export function EnvApiCallSection({ envId }: { envId: string }) {
  const perms = usePermissions(envId);
  const confirm = useConfirm();
  const canWrite = perms.has("env.settings:write") || perms.has("system.environment:write");
  const rules = useEnvApiCallRules(envId);
  const [drawer, setDrawer] = useState<{ open: boolean; editing: APICallRule | null }>({ open: false, editing: null });

  const del = useAction((id: string) => adminApi.deleteApiCallRule(envId, id), {
    invalidate: [adminKeys.envApiCallRules(envId)],
    success: C.deleted,
  });

  const columns: Column<APICallRule>[] = [
    { key: "name", title: A.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "prefix", title: A.cols.prefix, render: (_, r) => <Mono>{r.httpsPrefix}</Mono> },
    { key: "auth", title: A.cols.auth, width: 148, render: (_, r) => <Tag outline>{A.authTypes[r.authType] ?? r.authType}</Tag> },
    {
      key: "creds",
      title: A.cols.creds,
      width: 96,
      render: (_, r) => (r.authType === "none" ? msg.common.empty : r.hasCredentials ? C.configured : C.unconfigured),
    },
    { key: "updated", title: A.cols.updated, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: A.cols.actions,
      width: 132,
      render: (_, r) =>
        canWrite ? (
          <RowActions
            actions={[
              { key: "edit", label: C.edit, onClick: () => setDrawer({ open: true, editing: r }) },
              {
                key: "del",
                label: C.delete,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: A.deleteTitle(r.name),
                    content: A.deleteBody,
                    okText: C.delete,
                    danger: true,
                    onOk: () => del.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ];

  return (
    <>
      <Toolbar
        updatedAt={rules.dataUpdatedAt || undefined}
        onRefresh={() => void rules.refetch()}
        refreshing={rules.isFetching}
        actions={
          canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({ open: true, editing: null })}>
              {A.add}
            </Button>
          )
        }
      />
      <div className={s.noticePad}>
        <Notice type="info">{A.desc}</Notice>
      </div>
      <DataTable<APICallRule>
        inset
        rowKey={(r) => r.id}
        columns={columns}
        data={rules.data?.items ?? []}
        query={rules}
        empty={{ title: A.emptyTitle, description: A.emptyDesc }}
      />
      <ApiCallRuleDrawer
        envId={envId}
        open={drawer.open}
        editing={drawer.editing}
        onClose={() => setDrawer({ open: false, editing: null })}
      />
    </>
  );
}

interface ApiRuleFormVals {
  name: string;
  httpsPrefix: string;
  authType: string;
  token?: string;
  username?: string;
  password?: string;
  secret?: string;
}

function ApiCallRuleDrawer({
  envId,
  open,
  editing,
  onClose,
}: {
  envId: string;
  open: boolean;
  editing: APICallRule | null;
  onClose: () => void;
}) {
  const [form] = Form.useForm<ApiRuleFormVals>();
  const authType = Form.useWatch("authType", form) ?? "none";

  useEffect(() => {
    if (!open) return;
    form.setFieldsValue(
      editing
        ? { name: editing.name, httpsPrefix: editing.httpsPrefix, authType: editing.authType, token: "", username: "", password: "", secret: "" }
        : { name: "", httpsPrefix: "", authType: "none", token: "", username: "", password: "", secret: "" },
    );
  }, [open, editing, form]);

  const save = useAction(
    (vals: ApiRuleFormVals) => {
      const payload: APICallRuleInput = {
        name: vals.name.trim(),
        httpsPrefix: vals.httpsPrefix.trim(),
        authType: vals.authType,
        credentials: {
          token: vals.token?.trim() || undefined,
          username: vals.username?.trim() || undefined,
          password: vals.password || undefined,
          secret: vals.secret || undefined,
        },
      };
      return editing ? adminApi.updateApiCallRule(envId, editing.id, payload) : adminApi.createApiCallRule(envId, payload);
    },
    {
      invalidate: [adminKeys.envApiCallRules(envId)],
      success: A.saved,
      errorToast: false,
      onSuccess: onClose,
    },
  );

  return (
    <FormDrawer
      open={open}
      size={480}
      title={editing ? A.editTitle(editing.name) : A.add}
      submitText={C.save}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => void form.validateFields().then((v) => save.mutate(v))}
    >
      <Form form={form} layout="vertical">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="name" label={A.nameLabel} rules={[{ required: true, message: A.nameRequired }]}>
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="httpsPrefix" label={A.prefixLabel} rules={[{ required: true, message: A.prefixRequired }]}>
          <Input placeholder={A.prefixPlaceholder} />
        </Form.Item>
        <Form.Item name="authType" label={A.authLabel}>
          <Select options={Object.entries(A.authTypes).map(([value, label]) => ({ value, label }))} />
        </Form.Item>
        {authType === "bearer" && (
          <Form.Item name="token" label={A.tokenLabel} extra={editing?.hasCredentials ? C.secretHint : undefined}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        )}
        {authType === "basic" && (
          <>
            <Form.Item name="username" label={A.usernameLabel} extra={editing?.hasCredentials ? C.secretHint : undefined}>
              <Input autoComplete="off" />
            </Form.Item>
            <Form.Item name="password" label={A.passwordLabel} extra={editing?.hasCredentials ? C.secretHint : undefined}>
              <Input.Password autoComplete="new-password" />
            </Form.Item>
          </>
        )}
        {authType === "hmac_sha256" && (
          <Form.Item name="secret" label={A.secretLabel} extra={editing?.hasCredentials ? C.secretHint : undefined}>
            <Input.Password autoComplete="new-password" />
          </Form.Item>
        )}
      </Form>
    </FormDrawer>
  );
}

interface K8sFormVals {
  enabled: boolean;
  apiServer: string;
  namespace: string;
  imageRegistryHost: string;
  rolloutTimeoutSeconds: number;
  allowInsecureTls: boolean;
  caCertPem: string;
  bearerToken: string;
  kubeconfig: string;
}

type ClusterQuery = ReturnType<typeof useEnvIntegration>;

export function clusterStatus(envId: string, query: ClusterQuery) {
  const data = query.data;
  if (query.error || !data || data.scope !== envId || data.kind !== "k8s_cluster") return;
  if (data.source !== "environment" && data.source !== "unconfigured") return;
  const status = data.source === "environment" ? data.status : "unconfigured";
  if (!Object.hasOwn(C.statusLabels, status)) return;
  return { tone: integrationTone(status), label: C.statusLabels[status] };
}

export function EnvK8sSection({ envId, query }: { envId: string; query: ClusterQuery }) {
  const perms = useNavigation(envId);
  const data = query.data;
  const status = clusterStatus(envId, query);
  const error = query.error || perms.error;
  if (query.isLoading || perms.isLoading) return <div className={s.section} aria-busy><Skeleton active /></div>;
  if (isApiError(error) && error.status === 403) return <ForbiddenState description={KC.denied} />;
  if (!status || !data || error) return <ErrorState error={null} onRetry={() => {
    if (perms.error) void perms.refetch();
    else void query.refetch();
  }} />;
  const canWrite = perms.data?.permissions?.some((p) => p === "env.settings:write" || p === "system.environment:write");

  return (
    <CardScroll className={s.section}>
      <div className={s.sectionHead}>
        <h3 className={s.sectionTitle}>{K.title}</h3>
        <StatusDot tone={status.tone}>{status.label}</StatusDot>
      </div>
      <Notice>{K.desc}</Notice>
      {data.source === "environment" ? (
        <Descriptions columns={2} items={[
          { label: KC.credential, value: data.hasCredentials ? C.configured : C.unconfigured },
          { label: C.updatedAt, value: <Time value={data.updatedAt} /> },
          { label: C.lastTestedAt, value: <Time value={data.lastTestedAt} /> },
          { label: C.lastTestMessage, value: data.lastTestStatus === "failed" ? KC.failed : data.lastTestStatus === "passed" ? C.testPassed : undefined },
        ]} />
      ) : !canWrite && <Notice>{KC.missing}</Notice>}
      {canWrite && <ClusterForm key={data.updatedAt ?? data.source} envId={envId} data={data} />}
    </CardScroll>
  );
}

function ClusterForm({ envId, data }: { envId: string; data: IntegrationView }) {
  const confirm = useConfirm();
  const [form] = Form.useForm<K8sFormVals>();
  const [inputMode, setInputMode] = useState<"kubeconfig" | "manual">("kubeconfig");
  const [dirty, setDirty] = useState(false);
  useUnsavedGuard(dirty);
  const cfg = data.config ?? {};
  const enabled = Form.useWatch("enabled", form) ?? (data.enabled || data.source !== "environment");
  const server = Form.useWatch("apiServer", form)?.trim();
  const newServer = !!server && server !== cfg.apiServer;
  const initial: K8sFormVals = {
    enabled: data.enabled || data.source !== "environment",
    apiServer: "",
    namespace: String(cfg.namespace ?? "default"),
    imageRegistryHost: String(cfg.imageRegistryHost ?? ""),
    rolloutTimeoutSeconds: Number(cfg.rolloutTimeoutSeconds ?? 600) || 600,
    allowInsecureTls: Boolean(cfg.allowInsecureTls),
    caCertPem: "",
    bearerToken: "",
    kubeconfig: "",
  };

  const save = useAction(
    () => {
      const vals = form.getFieldsValue();
      const kubeconfig = inputMode === "kubeconfig" ? vals.kubeconfig?.trim() : "";
      const bearerToken = inputMode === "manual" ? vals.bearerToken?.trim() : "";
      const creds = kubeconfig ? { kubeconfig } : bearerToken ? { bearerToken } : undefined;
      // 后端优先使用 config 内的地址与 CA；上传新的 kubeconfig 时交由后端从新文件提取。
      return adminApi.saveEnvIntegration(envId, "k8s_cluster", {
        enabled: vals.enabled,
        config: {
          apiServer: kubeconfig ? "" : vals.apiServer?.trim() || cfg.apiServer || "",
          namespace: vals.namespace.trim(),
          imageRegistryHost: vals.imageRegistryHost.trim(),
          rolloutTimeoutSeconds: vals.rolloutTimeoutSeconds || 600,
          allowInsecureTls: vals.allowInsecureTls ?? initial.allowInsecureTls,
          caCertPem: kubeconfig ? "" : vals.caCertPem?.trim() || cfg.caCertPem || "",
        },
        credentials: creds,
      });
    },
    {
      invalidate: [adminKeys.envIntegration(envId, "k8s_cluster")],
      success: K.saved,
      errorToast: false,
      onSuccess: () => {
        setDirty(false);
        form.resetFields();
      },
    },
  );

  const test = useAction(() => adminApi.testEnvIntegration(envId, "k8s_cluster"), {
    invalidate: [adminKeys.envIntegration(envId, "k8s_cluster")],
    errorToast: false,
  });

  const remove = useAction(() => adminApi.deleteEnvIntegration(envId, "k8s_cluster"), {
    invalidate: [adminKeys.envIntegration(envId, "k8s_cluster")],
    success: C.deleted,
    errorToast: false,
    onSuccess: () => setDirty(false),
  });

  const onReadKubeconfigFile = (file: File | undefined) => {
    if (!file) return;
    const reader = new FileReader();
    reader.onload = () => {
      if (typeof reader.result === "string") {
        form.setFieldValue("kubeconfig", reader.result);
        setDirty(true);
      }
    };
    reader.readAsText(file);
  };

  const busy = save.isPending || test.isPending || remove.isPending;
  const error = save.error || test.error || remove.error;
  if (isApiError(error) && error.status === 403) return <ForbiddenState description={KC.denied} />;

  return (
    <Form
      form={form}
      layout="vertical"
      initialValues={initial}
      disabled={busy}
      className={s.formNarrow}
      onValuesChange={() => setDirty(true)}
      scrollToFirstError={{ focus: true }}
      onFinish={() => { if (!busy) save.mutate(); }}
    >
      <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
        <Switch />
      </Form.Item>
      <Form.Item label={K.inputMode}>
        <Radio.Group value={inputMode} onChange={(e) => setInputMode(e.target.value as "kubeconfig" | "manual")}>
          <Radio.Button value="kubeconfig">{K.modeKubeconfig}</Radio.Button>
          <Radio.Button value="manual">{K.modeManual}</Radio.Button>
        </Radio.Group>
      </Form.Item>
      {inputMode === "kubeconfig" ? (
        <Form.Item name="kubeconfig" label={K.kubeconfigLabel} rules={[{ required: enabled && !data.hasCredentials, whitespace: true, message: msg.common.fieldRequired(K.kubeconfigLabel) }]} extra={data?.hasCredentials ? C.secretHint : undefined}>
          <Input.TextArea className={s.clusterSecret} rows={6} spellCheck={false} autoComplete="off" placeholder={K.kubeconfigPlaceholder} />
        </Form.Item>
      ) : (
        <>
          <Form.Item name="apiServer" label={K.apiServer} rules={[{ required: enabled && !cfg.apiServer, whitespace: true, message: msg.common.fieldRequired(K.apiServer) }]}>
            <Input type="password" autoComplete="off" placeholder={cfg.apiServer ? KC.keep : undefined} />
          </Form.Item>
          <Form.Item name="bearerToken" label={K.bearerToken} dependencies={["apiServer"]}
            rules={[{ required: data.hasCredentials ? newServer : enabled, whitespace: true, message: newServer ? KC.changed : msg.common.fieldRequired(K.bearerToken) }]}
            extra={data.hasCredentials && !newServer ? C.secretHint : undefined}>
            <Input type="password" autoComplete="new-password" />
          </Form.Item>
          <Form.Item name="caCertPem" label={K.caCert}>
            <Input.TextArea className={s.clusterSecret} rows={3} spellCheck={false} autoComplete="off" placeholder={cfg.caCertPem ? KC.keep : undefined} />
          </Form.Item>
          <Form.Item name="allowInsecureTls" label={K.allowInsecure} valuePropName="checked">
            <Switch />
          </Form.Item>
        </>
      )}
      {inputMode === "kubeconfig" && (
        <Form.Item>
          <label>
            <input
              type="file"
              style={{ display: "none" }}
              onChange={(e) => onReadKubeconfigFile(e.target.files?.[0])}
            />
            <Button icon={<Upload size={14} aria-hidden />} onClick={(e) => (e.currentTarget.previousElementSibling as HTMLInputElement)?.click()}>
              {K.uploadKubeconfig}
            </Button>
          </label>
        </Form.Item>
      )}
      <Form.Item name="namespace" label={K.namespace}>
        <Input placeholder={K.namespacePlaceholder} />
      </Form.Item>
      <Form.Item name="imageRegistryHost" label={K.imageRegistryHost}>
        <Input placeholder={K.imageRegistryHostPlaceholder} />
      </Form.Item>
      <Form.Item name="rolloutTimeoutSeconds" label={K.rolloutTimeout}>
        <InputNumber min={30} max={7200} style={{ width: "100%" }} />
      </Form.Item>
      {!!error && <Notice type="error">{KC.operationFailed}</Notice>}
      {!error && !dirty && test.data?.scope === envId && test.data.kind === "k8s_cluster" && test.data.testedAt === data.lastTestedAt && (
        <Notice type={test.data.ok ? "success" : "error"}>{test.data.ok ? C.testPassed : KC.failed}</Notice>
      )}
      {data.configured && dirty && <Notice>{KC.testSaved}</Notice>}
      <FormActions>
        {data.source === "environment" && (
          <Button
            danger
            loading={remove.isPending}
            onClick={async () => {
              if (await confirm({ title: K.removeTitle, content: K.removeBody, okText: C.remove, danger: true })) remove.mutate();
            }}
          >
            {C.remove}
          </Button>
        )}
        {data.configured && data.enabled && (
          <Button loading={test.isPending} disabled={dirty} onClick={() => test.mutate()}>{C.test}</Button>
        )}
        <Button type="primary" htmlType="submit" loading={save.isPending}>{C.save}</Button>
      </FormActions>
    </Form>
  );
}

export function EnvDeliveryFilesSection({ envId }: { envId: string }) {
  const confirm = useConfirm();
  const [prefix, setPrefix] = useState("");
  const [page, setPage] = useState(1);
  const [uploading, setUploading] = useState(false);
  const [replacing, setReplacing] = useState<DeliveryFileEntry | null>(null);
  const files = useEnvDeliveryFiles(envId, prefix, page);

  const del = useAction((entry: DeliveryFileEntry) => adminApi.deleteDeliveryFile(envId, entry.key, entry.sha256 ?? ""), {
    invalidate: [adminKeys.envFiles(envId, prefix, page)],
    success: F.deleted,
  });

  const data = files.data;
  if (data && data.mode !== "native") {
    return (
      <div className={s.section}>
        <h3 className={s.sectionTitle}>{F.title}</h3>
        <Notice type="info">{data.mode === "external" ? F.externalMode(data.source) : F.unavailableMode}</Notice>
      </div>
    );
  }

  const segments = prefix ? prefix.replace(/\/$/, "").split("/") : [];
  const entries = data?.entries ?? [];

  const columns: Column<DeliveryFileEntry>[] = [
    {
      key: "key",
      title: F.cols.name,
      render: (_, r) => {
        const display = r.key.startsWith(prefix) ? r.key.slice(prefix.length) : r.key;
        if (r.folder) {
          return (
            <button type="button" className={s.crumbBtn} onClick={() => { setPrefix(r.key); setPage(1); }}>
              <Folder size={14} aria-hidden /> {display}
            </button>
          );
        }
        return <Mono>{display}</Mono>;
      },
    },
    { key: "size", title: F.cols.size, width: 112, align: "right", render: (_, r) => (r.folder ? msg.common.empty : formatBytes(r.size)) },
    { key: "mod", title: F.cols.modified, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.modified} /> },
    {
      key: "sha",
      title: F.cols.sha,
      width: 120,
      render: (_, r) => (r.sha256 ? <Mono>{r.sha256.slice(0, 12)}</Mono> : msg.common.empty),
    },
    {
      key: "ops",
      title: F.cols.actions,
      width: 176,
      render: (_, r) =>
        r.folder ? null : (
          <div className={s.inlineRow}>
            <a href={deliveryFileDownloadUrl(envId, r.key)} download>
              <RowAction>{F.download}</RowAction>
            </a>
            {data?.canWrite && (
              <RowActions
                actions={[
                  { key: "replace", label: F.replace, onClick: () => setReplacing(r) },
                  {
                    key: "del",
                    label: C.delete,
                    danger: true,
                    onClick: () =>
                      void confirm({
                        title: F.deleteTitle(r.key),
                        content: F.deleteBody,
                        okText: C.delete,
                        danger: true,
                        typeToConfirm: r.key.split("/").pop() || r.key,
                        onOk: () => del.mutateAsync(r),
                      }),
                  },
                ]}
              />
            )}
          </div>
        ),
    },
  ];

  return (
    <>
      <Toolbar
        updatedAt={files.dataUpdatedAt || undefined}
        onRefresh={() => void files.refetch()}
        refreshing={files.isFetching}
        actions={
          data?.canWrite && (
            <Button type="primary" icon={<Upload size={16} aria-hidden />} onClick={() => setUploading(true)}>
              {F.upload}
            </Button>
          )
        }
      >
        <div className={s.breadcrumb}>
          <button type="button" className={s.crumbBtn} onClick={() => { setPrefix(""); setPage(1); }}>
            {F.rootDir}
          </button>
          {segments.map((seg, i) => {
            const target = `${segments.slice(0, i + 1).join("/")}/`;
            return (
              <span key={target}>
                {" / "}
                <button type="button" className={s.crumbBtn} onClick={() => { setPrefix(target); setPage(1); }}>
                  {seg}
                </button>
              </span>
            );
          })}
          {data?.maxBytes ? <span className={s.muted}>{F.maxSize(formatBytes(data.maxBytes))}</span> : null}
        </div>
      </Toolbar>
      <DataTable<DeliveryFileEntry>
        inset
        rowKey={(r) => r.key}
        columns={columns}
        data={entries}
        query={files}
        empty={{ title: F.emptyTitle, description: F.emptyDesc }}
      />
      {uploading && (
        <UploadFileModal envId={envId} prefix={prefix} page={page} onClose={() => setUploading(false)} />
      )}
      {replacing && (
        <ReplaceFileModal envId={envId} entry={replacing} prefix={prefix} page={page} onClose={() => setReplacing(null)} />
      )}
    </>
  );
}

function UploadFileModal({
  envId,
  prefix,
  page,
  onClose,
}: {
  envId: string;
  prefix: string;
  page: number;
  onClose: () => void;
}) {
  const [keyPath, setKeyPath] = useState(prefix);
  const [file, setFile] = useState<File | null>(null);
  const upload = useAction(
    async () => {
      if (!file) throw new Error(F.fileRequired);
      const cleanKey = keyPath.trim().replace(/^\/+/, "");
      if (!cleanKey) throw new Error(F.pathRequired);
      return adminApi.uploadDeliveryFile(envId, cleanKey, file);
    },
    {
      invalidate: [adminKeys.envFiles(envId, prefix, page)],
      success: F.uploaded,
      errorToast: false,
      onSuccess: onClose,
    },
  );

  return (
    <FormModal
      open
      width={480}
      title={F.uploadTitle}
      submitText={F.upload}
      submitting={upload.isPending}
      onClose={onClose}
      onSubmit={() => upload.mutate()}
    >
      <Form layout="vertical">
        {!!upload.error && <Notice type="error">{errorText(upload.error)}</Notice>}
        <Form.Item label={F.fileLabel} required>
          <input
            type="file"
            onChange={(e) => {
              const f = e.target.files?.[0] ?? null;
              setFile(f);
              if (f && (!keyPath || keyPath === prefix)) setKeyPath(`${prefix}${f.name}`);
            }}
          />
        </Form.Item>
        <Form.Item label={F.pathLabel} required>
          <Input value={keyPath} onChange={(e) => setKeyPath(e.target.value)} placeholder={F.pathPlaceholder} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}

function ReplaceFileModal({
  envId,
  entry,
  prefix,
  page,
  onClose,
}: {
  envId: string;
  entry: DeliveryFileEntry;
  prefix: string;
  page: number;
  onClose: () => void;
}) {
  const confirm = useConfirm();
  const [file, setFile] = useState<File | null>(null);
  const replace = useAction(
    async () => {
      if (!file) throw new Error(F.fileRequired);
      return adminApi.replaceDeliveryFile(envId, entry.key, entry.sha256 ?? "", file);
    },
    {
      invalidate: [adminKeys.envFiles(envId, prefix, page)],
      success: F.replaced,
      errorToast: false,
      onSuccess: onClose,
    },
  );

  const fileName = entry.key.split("/").pop() || entry.key;

  const onSubmit = () => {
    if (!file) {
      replace.mutate();
      return;
    }
    void confirm({
      title: F.replaceTitle(entry.key),
      content: F.deleteBody,
      okText: F.replace,
      warning: true,
      typeToConfirm: fileName,
      onOk: () => replace.mutateAsync(),
    });
  };

  return (
    <FormModal
      open
      width={480}
      title={F.replaceTitle(entry.key)}
      submitText={F.replace}
      submitting={replace.isPending}
      onClose={onClose}
      onSubmit={onSubmit}
    >
      <Form layout="vertical">
        {!!replace.error && <Notice type="error">{errorText(replace.error)}</Notice>}
        <Form.Item label={F.fileLabel} required>
          <input type="file" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
