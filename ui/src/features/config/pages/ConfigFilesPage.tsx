// 配置文件（docs/design/页面设计.md 7.10，P2、P3）：左栏顶部切换“配置文件”“容器清单”。
// 配置文件按部署目标分组，右栏是选中文件的内容和修订：第一次保存是 V1，内容变化生成下一修订；保存前显示“当前修改差异”；可以选回旧修订（另存为新修订）。
// 容器清单按服务列出（sections/ContainerManifestsPane.tsx）。
// 地址：config/files、config/files/{id}（查看旧修订用 ?rev=）；config/files/manifests、config/files/manifests/{服务}。
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, Navigate, useLocation, useNavigate, useParams, useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { App, Button, Flex, Form, Input, Segmented, Select, Tag, Typography } from "antd";
import { FileText, Pencil } from "lucide-react";
import { msg } from "@/i18n";
import { CodeEditor, CodeViewer, DiffViewer } from "@/components/Code/Code";
import { envHref } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction, errorText } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import { configKeys, fileApi, useConfigFiles, useConfigFileVersions, useDeployTargets, type ConfigFile } from "../api";
import { useManifestCluster } from "@/lib/env/manifestCluster";
import { ContainerManifestsPane } from "../sections/ContainerManifestsPane";
import { languageOf, useEnvAccess } from "../util";
import s from "../config.module.css";
import { BlockState, ConfirmProvider, EmptyState, ErrorState, FormDrawer, FormModal, Notice, PageLoading, Panel, SideList, SplitPanel, useCloseGuard, useConfirm, useUnsavedGuard } from "@/foundation";

const F = msg.config.files;
const NAME_RULE = /\.(properties|ya?ml)$/i;

export function ConfigFilesPage({ section = "files" }: { section?: "files" | "manifests" }) {
  const { env, can } = useEnvAccess();
  const navigate = useNavigate();
  const canWrite = can("config.file:write");
  const cluster = useManifestCluster(env);
  const location = useLocation();
  const M = F.manifests;
  const files = envHref(env, "config/files");
  if (section === "manifests" && !cluster.ready) {
    if (cluster.loading) return <Panel
      padding="none"
    >
      <BlockState title={M.clusterLoading} />
    </Panel>;
    if (cluster.state !== "unknown") return <Navigate replace to={files} state={{ fromManifest: env }} />;
    return (
      <Panel
        padding="none"
      >
        <BlockState title={M.clusterError} action={
          <><Button onClick={cluster.retry}>{msg.common.retry}</Button> <Link to={files}>{F.sections.files}</Link></>
        } />
      </Panel>
    );
  }
  const head = cluster.ready ? (
    <Segmented
      block
      value={section}
      onChange={(v) => navigate(envHref(env, v === "manifests" ? "config/files/manifests" : "config/files"))}
      options={[
        { value: "files", label: F.sections.files },
        { value: "manifests", label: F.sections.manifests },
      ]}
      aria-label={F.sectionLabel}
    />
  ) : cluster.loading ? null : cluster.state === "unknown" ? (
    <Notice type="error" action={<Button type="link" onClick={cluster.retry}>{msg.common.retry}</Button>}>{M.clusterError}</Notice>
  ) : location.state?.fromManifest === env ? (
    <Notice action={can("system.environment:read") && <Link to={`/console/admin/environments/${encodeURIComponent(env)}/k8s`}>{M.manageCluster}</Link>}>
      {cluster.state === "denied" ? M.clusterDenied : cluster.state === "disabled" ? M.clusterDisabled : M.clusterMissing}
    </Notice>
  ) : null;
  // 两个类别是不同的组件：切换时搜索词和新建抽屉随之重置。
  return section === "manifests"
    ? <ContainerManifestsPane key={`${env}:${canWrite}:${can("delivery.project:read")}:${can("delivery.param:read")}`} env={env} canWrite={canWrite} head={head}
        canReadCatalog={can("delivery.project:read")} canReadParams={can("delivery.param:read")}
        namespace={cluster.namespace} failedTest={cluster.failedTest} />
    : <ConfigFileList key={`${env}:${canWrite}`} env={env} canWrite={canWrite} head={head} />;
}

function ConfigFileList({ env, canWrite, head }: { env: string; canWrite: boolean; head: ReactNode }) {
  const { id } = useParams();
  const navigate = useNavigate();
  const files = useConfigFiles(env);
  const targets = useDeployTargets(env);
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);
  const all = useMemo(() => files.isError ? [] : files.data?.items ?? [], [files.data, files.isError]);
  const selected = all.find((f) => f.id === id);
  usePageCrumbs([selected && { label: selected.name }]);

  const targetName = (slug: string) => targets.data?.environments.find((t) => t.slug === slug)?.name ?? slug;
  const appName = (slug: string) => targets.data?.applications.find((a) => a.slug === slug)?.name || slug;
  const groups = useMemo(() => {
    const kw = q.trim().toLowerCase();
    const m = new Map<string, ConfigFile[]>();
    for (const f of all) {
      if (kw && !f.name.toLowerCase().includes(kw)) continue;
      const list = m.get(f.environment) ?? [];
      list.push(f);
      m.set(f.environment, list);
    }
    return [...m.entries()].sort(([a], [b]) => a.localeCompare(b));
  }, [all, q]);

  const open = (f: ConfigFile) => navigate(envHref(env, `config/files/${encodeURIComponent(f.id)}`));

  let right;
  if (files.error) right = <ErrorState error={files.error} onRetry={() => void files.refetch()} />;
  else if (files.isLoading) right = <PageLoading />;
  else if (!all.length) {
    right = <EmptyState title={F.emptyTitle} description={F.emptyDesc} action={canWrite ? <Button type="primary" onClick={() => setCreating(true)}>{F.create}</Button> : undefined} />;
  } else if (!selected) {
    right = id ? <BlockState icon={<FileText size={40} strokeWidth={1.2} aria-hidden />} title={msg.shell.states.objectGone(F.listLabel)} /> : <BlockState icon={<FileText size={40} strokeWidth={1.2} aria-hidden />} title={F.pick} />;
  } else {
    right = (
      <ConfirmProvider key={`${env}:${selected.id}:${canWrite ? 1 : 0}`}>
        <FileDetail key={selected.id} env={env} file={selected} targetName={targetName(selected.environment)} appName={selected.application && appName(selected.application)} canWrite={canWrite} />
      </ConfirmProvider>
    );
  }

  return (
    <>
      <SplitPanel
        side={<SideList
          label={F.listLabel}
          head={head}
          search={{ value: q, onChange: setQ, placeholder: F.search }}
          groups={groups.map(([target, list]) => ({
            label: targetName(target),
            items: list.map((f) => ({ key: f.id, label: f.name, count: F.revision(f.version), title: f.name })),
          }))}
          selected={id}
          onSelect={(fid) => { const f = all.find((x) => x.id === fid); if (f) open(f); }}
          empty={files.isLoading ? undefined : all.length > 0 ? F.noMatch : F.emptyTitle}
          create={canWrite ? { label: F.create, onClick: () => setCreating(true) } : undefined}
        />}
      >
        {right}
      </SplitPanel>
      {canWrite && (
        <CreateFileDrawer
          env={env}
          open={creating}
          targets={targets.data?.environments ?? []}
          applications={(targets.data?.applications ?? []).filter((a) => !a.archived)}
          onClose={() => setCreating(false)}
          onCreated={(f) => { setCreating(false); setQ(""); open(f); }}
        />
      )}
    </>
  );
}

interface EditBase {
  version: number;
  versionId: string;
  content: string;
}

function FileDetail({ env, file, targetName, appName, canWrite }: { env: string; file: ConfigFile; targetName: string; appName?: string; canWrite: boolean }) {
  const [sp, setSp] = useSearchParams();
  const client = useQueryClient();
  const versions = useConfigFileVersions(env, file.id);
  const { message } = App.useApp();
  const confirm = useConfirm();
  const [editBase, setEditBase] = useState<EditBase | null>(null);
  const editing = editBase !== null;
  const [draft, setDraft] = useState(file.content);
  const [reviewing, setReviewing] = useState(false);
  const [conflict, setConflict] = useState(false);
  const [compare, setCompare] = useState<ConfigFile | null>(null);
  const [compareDraftLatest, setCompareDraftLatest] = useState(false);

  const dirty = editing && editBase !== null && draft !== editBase.content;
  const remoteAdvanced = editing && editBase !== null && (file.version !== editBase.version || file.versionId !== editBase.versionId);
  useUnsavedGuard(dirty);
  useEffect(() => {
    if (remoteAdvanced) setReviewing(false);
  }, [remoteAdvanced]);

  // 严格区分合法 V0（?rev=0）与未传 rev，避免旧版 V0 修订被当作 0 假值忽略。
  const rawRev = sp.get("rev");
  const hasRevParam = rawRev !== null && rawRev !== "";
  const revParam = hasRevParam && /^\d+$/.test(rawRev) ? Number(rawRev) : undefined;
  const viewing = revParam !== undefined && revParam !== file.version
    ? versions.data?.items.find((v) => v.version === revParam)
    : undefined;
  const revMissing = hasRevParam && revParam !== file.version && versions.isSuccess && !viewing;
  const lang = languageOf(file.name);

  const save = useAction(
    (req: { expectedVersion: number; content: string }) => fileApi.update(env, file.id, req),
    {
      invalidate: [configKeys.files(env), configKeys.fileHistory(env, file.id)],
      errorToast: false,
      onSuccess: (r) => {
        void message.success(F.saved(r.version));
        setEditBase(null);
        setReviewing(false);
        setConflict(false);
        setCompareDraftLatest(false);
        if (sp.has("rev")) setSp((p) => { p.delete("rev"); return p; }, { replace: true });
      },
    },
  );

  const onSaveError = (err: unknown) => {
    if (isApiError(err) && err.status === 409) {
      setConflict(true);
      setReviewing(false);
      void client.invalidateQueries({ queryKey: configKeys.files(env) });
      void client.invalidateQueries({ queryKey: configKeys.fileHistory(env, file.id) });
    }
  };

  const restore = (v: ConfigFile) => {
    const expectedVersion = file.version;
    void confirm({
      title: F.restoreTitle(v.version),
      content: F.restoreBody,
      okText: F.restore,
      onOk: () => save.mutateAsync({ expectedVersion, content: v.content }, { onError: onSaveError }),
    });
  };

  const exitEdit = () => {
    setEditBase(null);
    setDraft(file.content);
    setConflict(false);
    setReviewing(false);
    setCompareDraftLatest(false);
    save.reset();
  };

  const rebaseToLatest = () => {
    setEditBase({ version: file.version, versionId: file.versionId, content: file.content });
    setConflict(false);
    setCompareDraftLatest(false);
    save.reset();
  };

  const cancelEdit = useCloseGuard(dirty, exitEdit);
  const canOpenReview = dirty && !conflict && !remoteAdvanced && !save.isPending;
  const lookingUp = hasRevParam && revParam !== file.version && versions.isLoading;
  const back = () => setSp((p) => { p.delete("rev"); return p; }, { replace: true });

  return (
    <Panel
      variant="plain"
      padding="none"
      title={
        <Flex align="center" gap={12}>
          <Typography.Text strong ellipsis>{file.name}</Typography.Text>
          <Tag variant="outlined">{targetName}</Tag>
          {appName && <Tag variant="outlined" title={F.application}>{appName}</Tag>}
          <Tag>{F.revision(file.version)}</Tag>
        </Flex>
      }
      extra={
        <Flex align="center" gap={8}>
          {canWrite && !editing && !hasRevParam && (
            <Button icon={<Pencil size={16} aria-hidden />} onClick={() => {
              setEditBase({ version: file.version, versionId: file.versionId, content: file.content });
              setDraft(file.content);
              setConflict(false);
              save.reset();
            }}>{F.edit}</Button>
          )}
          {editing && (
            <>
              <Button onClick={() => void cancelEdit()} disabled={save.isPending}>{F.cancelEdit}</Button>
              <Button type="primary" title={!dirty ? F.noChange : undefined} disabled={!canOpenReview} onClick={() => setReviewing(true)}>{F.save}</Button>
            </>
          )}
        </Flex>
      }
    >
      <div className={s.paneFrame}>
        <div className={s.paneBody}>
          {versions.error && (
            <Notice type="error" action={<Button onClick={() => void versions.refetch()}>{msg.common.retry}</Button>}>
              {errorText(versions.error)}
            </Notice>
          )}
          {hasRevParam && revParam === file.version && (
            <Notice action={<Button type="link" onClick={back}>{F.backCurrent}</Button>}>{F.viewing(file.version)}</Notice>
          )}
          {viewing && (
            <Notice type="info" action={<Button type="link" onClick={back}>{F.backCurrent}</Button>}>
              {F.viewing(viewing.version)}
            </Notice>
          )}
          {editing && !dirty && !remoteAdvanced && !conflict && <Notice>{F.noChange}</Notice>}
          {revMissing && (
            <Notice type="warning" action={<Button type="link" onClick={back}>{F.backCurrent}</Button>}>
              {F.revMissing}
            </Notice>
          )}
          {(conflict || remoteAdvanced) && (
            <Notice
              type="warning"
              action={
                editing && remoteAdvanced ? (
                  <Flex gap={8} wrap align="center">
                    <Button size="small" onClick={() => setCompareDraftLatest(true)}>{F.compareLatest}</Button>
                    <Button size="small" type="primary" onClick={rebaseToLatest}>{F.rebaseLatest(file.version)}</Button>
                  </Flex>
                ) : <Button onClick={() => void client.invalidateQueries({ queryKey: configKeys.files(env) })}>{F.retryLatest}</Button>
              }
            >
              {remoteAdvanced && editBase ? F.conflictWithLatest(editBase.version, file.version) : F.conflict}
            </Notice>
          )}
          <div className={s.editorFill}>
            {lookingUp ? <PageLoading /> : hasRevParam && versions.error ? null : editing
              ? <CodeEditor value={draft} onChange={setDraft} language={lang} ariaLabel={file.name} fill onSave={() => canOpenReview && setReviewing(true)} />
              : <CodeViewer value={viewing ? viewing.content : file.content} language={lang} ariaLabel={file.name} fill />}
          </div>
        </div>
        <div className={s.revList} aria-label={F.revisions}>
          {(!versions.error ? versions.data?.items ?? [] : []).map((v) => {
            const isCurrent = v.version === file.version;
            const on = viewing ? viewing.version === v.version : isCurrent;
            const sameAsCurrent = v.content === file.content;
            return (
              <div key={v.versionId} className={[s.revRow, on ? s.revOn : ""].join(" ")}>
                <span className={s.revName}>{F.revision(v.version)}</span>
                {isCurrent && <Tag>{F.current}</Tag>}
                {!isCurrent && (
                  <span className={s.revActions}>
                    <Button type="link" disabled={editing} onClick={() => setSp((p) => { p.set("rev", String(v.version)); return p; }, { replace: true })}>{F.viewRevision}</Button>
                    <Button type="link" onClick={() => setCompare(v)}>{F.compare}</Button>
                    {canWrite && !editing && (
                      <Button type="link" disabled={sameAsCurrent} title={sameAsCurrent ? F.restoreSameContent : undefined} onClick={() => restore(v)}>{F.restore}</Button>
                    )}
                  </span>
                )}
              </div>
            );
          })}
        </div>
      </div>
      <FormModal
        open={reviewing}
        title={F.diffTitle}
        width={800}
        onClose={() => setReviewing(false)}
        onSubmit={() => editBase && canOpenReview && save.mutate({ expectedVersion: editBase.version, content: draft }, { onError: onSaveError })}
        submitting={save.isPending}
        submitText={F.save}
        error={save.error && !conflict ? errorText(save.error) : undefined}
      >
        <Notice type="info">{F.diffBody}</Notice>
        <DiffViewer before={editBase?.content ?? file.content} after={draft} language={lang} />
      </FormModal>
      <FormModal open={!!compare} title={compare ? `${F.revision(compare.version)} · ${F.revision(file.version)}` : ""} width={800} onClose={() => setCompare(null)} onSubmit={() => setCompare(null)} readOnly>
        {compare && <DiffViewer before={compare.content} after={file.content} language={lang} />}
      </FormModal>
      <FormModal
        open={compareDraftLatest}
        title={F.compareLatestTitle(file.version)}
        width={800}
        onClose={() => setCompareDraftLatest(false)}
        onSubmit={() => setCompareDraftLatest(false)}
        readOnly
      >
        <DiffViewer before={file.content} after={draft} language={lang} />
      </FormModal>
    </Panel>
  );
}

interface NewFile {
  name: string;
  environment: string;
  application?: string;
  content: string;
}

type Choice = { slug: string; name: string };

function CreateFileDrawer({ env, open, targets, applications, onClose, onCreated }: { env: string; open: boolean; targets: Choice[]; applications: Choice[]; onClose: () => void; onCreated: (f: ConfigFile) => void }) {
  const [form] = Form.useForm<NewFile>();
  const [dirty, setDirty] = useState(false);
  const name = (Form.useWatch("name", form) as string | undefined) ?? "";
  const create = useAction((v: NewFile) => fileApi.create(env, { name: v.name.trim(), environment: v.environment, ...(v.application ? { application: v.application } : {}), content: v.content }), {
    form,
    success: F.created,
    invalidate: [configKeys.files(env)],
    errorToast: false,
    onSuccess: (f) => { form.resetFields(); setDirty(false); onCreated(f); },
  });
  return (
    <FormDrawer
      open={open}
      title={F.formTitle}
      onClose={() => { form.resetFields(); setDirty(false); create.reset(); onClose(); }}
      onSubmit={() => form.submit()}
      submitting={create.isPending}
      submitText={msg.config.itemForm.create}
      error={create.error ? errorText(create.error) : undefined}
      dirty={dirty}
    >
      <Form form={form} layout="vertical" initialValues={{ content: "" }} onFinish={(v) => create.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item name="name" label={F.name} extra={F.nameRule}
          rules={[{ required: true, whitespace: true, message: F.nameRequired }, { pattern: NAME_RULE, message: F.nameRule }]}>
          <Input placeholder={F.namePlaceholder} maxLength={128} autoFocus spellCheck={false} />
        </Form.Item>
        <Form.Item name="environment" label={F.target} rules={[{ required: true, message: F.targetRequired }]}>
          <Select options={targets.map((t) => ({ value: t.slug, label: t.name || t.slug }))} />
        </Form.Item>
        <Form.Item name="application" label={F.application} extra={F.applicationHint}>
          <Select allowClear showSearch optionFilterProp="label" placeholder={F.applicationAny}
            options={applications.map((a) => ({ value: a.slug, label: a.name ? F.targetOption(a.name, a.slug) : a.slug }))} />
        </Form.Item>
        <Form.Item name="content" label={F.content} extra={F.sizeLimit} rules={[{ required: true, message: F.contentRequired }]}>
          <CodeEditor value="" language={languageOf(name)} ariaLabel={F.content} minHeight={320} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
