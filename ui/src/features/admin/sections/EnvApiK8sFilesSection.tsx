// 环境详情 · 接口调用规则、容器集群与交付文件分区（DESIGN.md 7.7、D1、R1、R2）。
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Button, Form, Input, InputNumber, Radio, Select, Skeleton, Switch } from "antd";
import { Folder, Plus, Upload } from "lucide-react";
import { msg } from "@/i18n";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { RowAction } from "@/components/IconButton/IconButton";
import { CardScroll } from "@/components/Card/Card";
import { ErrorState, ForbiddenState } from "@/components/States/States";
import type { ClusterAccess, useClusterQuery } from "../cluster/access";
import { denied, useClusterAction } from "../cluster/action";
import { cluster as KC } from "../integrationMessages.json";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormActions, FormDrawer, FormModal, useUnsavedGuard } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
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

import { useQueryClient } from "@tanstack/react-query";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { isApiError } from "@/lib/request/errors";
import type { FilesAccess } from "../deliveryFiles/access";
import { ancestors, fingerprint, type Directory, type Position } from "../deliveryFiles/model";
import { useChange } from "../deliveryFiles/useChange";
import Files from "../deliveryFiles/messages.json";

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

export function EnvK8sSection({ access, query }: { access: ClusterAccess; query: ReturnType<typeof useClusterQuery> }) {
  const action = useClusterAction(access, query);
  const data = query.data;
  const status = clusterStatus(access.id, query);
  if (query.isFetching || query.isLoading) return <div className={s.section} aria-busy><Skeleton active /></div>;
  if (denied(query.error) || action.denied) return <div className={s.section}>
    <ForbiddenState description={KC.denied} />
    <Button onClick={access.refresh}>{msg.common.retry}</Button>
  </div>;
  if (action.uncertain) return <ErrorState error={null} title={KC.unconfirmed} onRetry={action.retry} />;
  if (!status || !data || query.error) return <ErrorState error={null} onRetry={action.retry} />;
  const canWrite = access.write;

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
      {canWrite && <ClusterForm key={data.updatedAt ?? data.source} data={data} action={action} />}
    </CardScroll>
  );
}

function ClusterForm({ data, action }: { data: IntegrationView; action: ReturnType<typeof useClusterAction> }) {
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

  const reader = useRef<FileReader | null>(null);
  useLayoutEffect(() => () => reader.current?.abort(), []);
  const save = () => {
    reader.current?.abort();
    const vals = form.getFieldsValue();
    const kubeconfig = inputMode === "kubeconfig" ? vals.kubeconfig?.trim() : "";
    const bearerToken = inputMode === "manual" ? vals.bearerToken?.trim() : "";
    const creds = kubeconfig ? { kubeconfig } : bearerToken ? { bearerToken } : undefined;
    // 后端优先使用 config 内的地址与 CA；上传新的 kubeconfig 时交由后端从新文件提取。
    void action.run({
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
  };

  const reset = () => {
    reader.current?.abort();
    action.reset();
    form.resetFields();
    setInputMode("kubeconfig");
    setDirty(false);
  };

  const onReadKubeconfigFile = (file: File | undefined) => {
    if (!file) return;
    reader.current?.abort();
    const next = new FileReader();
    reader.current = next;
    next.onload = () => {
      if (reader.current === next && typeof next.result === "string") {
        form.setFieldValue("kubeconfig", next.result);
        setDirty(true);
      }
    };
    next.readAsText(file);
  };

  const busy = !!action.pending;
  const error = action.failed;
  const test = action.test;

  return (
    <Form
      form={form}
      layout="vertical"
      initialValues={initial}
      disabled={busy}
      className={s.formNarrow}
      onValuesChange={() => setDirty(true)}
      scrollToFirstError={{ focus: true }}
      onFinish={() => { if (!busy) save(); }}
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
              onChange={(e) => { onReadKubeconfigFile(e.target.files?.[0]); e.target.value = ""; }}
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
      {!error && !dirty && test && test.testedAt === data.lastTestedAt && (
        <Notice type={test.ok ? "success" : "error"}>{test.ok ? C.testPassed : KC.failed}</Notice>
      )}
      {data.configured && dirty && <Notice>{KC.testSaved}</Notice>}
      <FormActions>
        {data.source === "environment" && (
          <Button
            danger
            loading={action.pending === "remove"}
            onClick={async () => {
              if (await confirm({ title: K.removeTitle, content: K.removeBody, okText: C.remove, danger: true })) void action.run("remove");
            }}
          >
            {C.remove}
          </Button>
        )}
        {data.configured && data.enabled && (
          <Button loading={action.pending === "test"} disabled={dirty} onClick={() => void action.run("test")}>{C.test}</Button>
        )}
        {dirty && <Button onClick={reset}>{KC.cancel}</Button>}
        <Button type="primary" htmlType="submit" loading={action.pending === "save"}>{C.save}</Button>
      </FormActions>
    </Form>
  );
}

export function EnvDeliveryFilesSection({ access }: { access: FilesAccess }) {
  const client = useQueryClient();
  const [position, setPosition] = useState<Position>({ prefix: "", page: 1 });
  const parents = useRef(new Map<string, number>());
  const { prefix, page } = position;
  const files = useEnvDeliveryFiles(access.id, prefix, page, access.key);
  const data = !files.isFetching && !files.error && files.isFetchedAfterMount && access.current() ? files.data : undefined;
  const move = (next: Position) => {
    if (!access.current()) return;
    if (next.prefix !== prefix) parents.current.set(prefix, page);
    setPosition({ prefix: next.prefix, page: next.page });
  };
  const refresh = () => { if (access.current()) void files.refetch(); };
  const home = (path: string) => path === prefix && page === 1 ? refresh() :
    move({ prefix: path, page: path === prefix ? 1 : parents.current.get(path) ?? 1 });
  const showResult = (view: Directory) => {
    client.setQueryData([...adminKeys.envFiles(access.id, view.prefix, view.page), access.key], view);
    move(view);
  };

  if (files.error) {
    if (isApiError(files.error) && [401, 403, 404].includes(files.error.status))
      return <Notice type="warning" action={<Button onClick={access.refresh}>{msg.common.retry}</Button>}>{Files.denied}</Notice>;
    return <ErrorState error={new Error(Files.failed)} onRetry={refresh} />;
  }
  if (!data) return <Skeleton active />;
  if (data.mode !== "native") return <div className={s.section}>
    <h3 className={s.sectionTitle}>{F.title}</h3>
    <Notice action={<Button onClick={refresh}>{msg.common.refresh}</Button>}>
      {data.mode === "external" ? F.externalMode(data.source) : F.unavailableMode}
    </Notice>
  </div>;
  return <ConfirmProvider key={JSON.stringify([access.key, prefix, page, files.dataUpdatedAt])}>
    <DirectoryTable access={access} view={data} refresh={refresh} updatedAt={files.dataUpdatedAt}
      move={move} home={home} showResult={showResult} />
  </ConfirmProvider>;
}

function DirectoryTable({ access, view, updatedAt, refresh, move, home, showResult }: {
  access: FilesAccess; view: Directory; updatedAt: number; refresh: () => void;
  move: (next: Position) => void; home: (prefix: string) => void; showResult: (view: Directory) => void;
}) {
  const { prefix, page, entries, hasMore } = view;
  const write = view.canWrite && access.write;
  const change = useChange(access, view, showResult);
  const columns: Column<DeliveryFileEntry>[] = [
    {
      key: "key", title: F.cols.name,
      render: (_, r) => r.folder ?
        <button type="button" className={s.crumbBtn} onClick={() => move({ prefix: r.key, page: 1 })}>
          <Folder size={14} aria-hidden /> {r.key.slice(prefix.length)}
        </button> : <Mono>{r.key.slice(prefix.length)}</Mono>,
    },
    { key: "size", title: F.cols.size, width: 112, align: "right", render: (_, r) => r.folder ? msg.common.empty : formatBytes(r.size) },
    { key: "mod", title: F.cols.modified, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.modified} /> },
    { key: "sha", title: F.cols.sha, width: 120,
      render: (_, r) => r.sha256 ? <Mono>{r.sha256.slice(0, 12)}</Mono> : msg.common.empty },
    {
      key: "ops", title: F.cols.actions, width: 176,
      render: (_, r) => r.folder ? null : <div className={s.inlineRow}>
        <a href={deliveryFileDownloadUrl(access.id, r.key)} download><RowAction>{F.download}</RowAction></a>
        {write && fingerprint(r) && <RowActions actions={[
          { key: "replace", label: F.replace, onClick: () => change.replace(r) },
          { key: "del", label: C.delete, danger: true, onClick: () => change.remove(r) },
        ]} />}
      </div>,
    },
  ];
  return <>
    <Toolbar updatedAt={updatedAt} onRefresh={refresh}
      actions={write && <Button type="primary" disabled={change.busy} icon={<Upload size={16} />} onClick={change.upload}>{F.upload}</Button>}>
      <div className={s.breadcrumb}>
        <button type="button" className={s.crumbBtn} onClick={() => home("")}>{F.rootDir}</button>
        {ancestors(prefix).map(segment => <span key={segment.prefix}>{" / "}
          <button type="button" className={s.crumbBtn} onClick={() => home(segment.prefix)}>{segment.name}</button>
        </span>)}
        <span className={s.muted}>{msg.common.pageOf(page)}</span>
        {view.maxBytes ? <span className={s.muted}>{F.maxSize(formatBytes(view.maxBytes))}</span> : null}
      </div>
    </Toolbar>
    {!write && <Notice>{Files.readOnly}</Notice>}
    {write && entries.some(r => !r.folder && !fingerprint(r)) && <Notice type="warning">{Files.unverified}</Notice>}
    <DataTable<DeliveryFileEntry> rowKey={r => r.key} columns={columns} data={entries}
      query={{ isLoading: false, isFetching: false, error: null, refetch: refresh }}
      cursor={{ hasPrev: page > 1, hasNext: hasMore,
        onPrev: () => move({ prefix, page: page - 1 }), onNext: () => move({ prefix, page: page + 1 }) }}
      empty={{ title: F.emptyTitle, description: write && page === 1 ? F.emptyDesc : undefined }} />
    {change.draft && <ConfirmProvider><FileDialog change={change} /></ConfirmProvider>}
  </>;
}

function FileDialog({ change }: { change: ReturnType<typeof useChange> }) {
  const confirm = useConfirm();
  const { draft, issue, latest, busy } = change;
  if (!draft) return null;
  const remove = draft.kind === "delete";
  const create = draft.kind === "upload";
  return <FormModal open width={520} dirty={change.dirty} readOnly={change.readOnly} danger={remove}
    title={remove ? F.deleteTitle(draft.key) : create ? F.uploadTitle : F.replaceTitle(draft.key)}
    submitText={remove ? C.delete : latest?.entry ? Files.overwrite : create ? F.upload : F.replace}
    submitting={busy} onClose={change.close} onSubmit={() => change.submit(confirm)}>
    <Form layout="vertical">
      {!remove && <Form.Item label={F.fileLabel} required>
        <input type="file" aria-label={F.fileLabel} disabled={busy || (!!issue && issue !== "conflict")}
          onChange={e => change.choose(e.target.files?.[0])} />
      </Form.Item>}
      {create && <Form.Item label={F.pathLabel} required>
        <Input aria-label={F.pathLabel} value={draft.key} disabled={busy || (!!issue && issue !== "conflict")}
          onChange={e => change.setPath(e.target.value)} placeholder={F.pathPlaceholder} />
      </Form.Item>}
      {issue && <Notice type="warning" action={<Button size="small" disabled={busy} onClick={change.reload}>
        {issue === "conflict" ? Files.compare : Files.check}
      </Button>}><span>{Files[issue]}</span></Notice>}
      {latest && <Descriptions columns={1} items={[
        { label: F.pathLabel, value: draft.key },
        { label: Files.before, value: draft.entry?.sha256 ?? msg.common.empty },
        { label: Files.now, value: latest.entry ? latest.entry.sha256 ?? Files.unverified : create ? Files.absent : Files.missing },
      ]} />}
      {change.error && <Notice type="error">{change.error}</Notice>}
    </Form>
  </FormModal>;
}
