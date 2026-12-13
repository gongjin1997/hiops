// 配置文件（DESIGN.md 7.10，P2、P3）：左栏顶部切换“配置文件”“容器清单”。
// 配置文件按部署目标分组，右栏是选中文件的内容和修订：第一次保存是 V1，内容变化生成下一修订；保存前显示“当前修改差异”；可以选回旧修订（另存为新修订）。
// 容器清单按服务列出（sections/ContainerManifestsPane.tsx）。
// 地址：config/files、config/files/{id}（查看旧修订用 ?rev=）；config/files/manifests、config/files/manifests/{服务}。
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, Navigate, useLocation, useNavigate, useParams, useSearchParams } from "react-router";
import { App, Button, Form, Input, Segmented, Select } from "antd";
import { FileText, Pencil } from "lucide-react";
import { msg } from "@/i18n";
import { PageCard, Pane, SplitCard } from "@/components/Card/Card";
import { SideList } from "@/components/SideList/SideList";
import { CodeEditor, CodeViewer, DiffViewer } from "@/components/Code/Code";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal, useUnsavedGuard } from "@/components/Overlay/Forms";
import { BlockState, EmptyState, ErrorState } from "@/components/States/States";
import { Tag } from "@/components/Status/Status";
import { envHref } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction, errorText } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import { configKeys, fileApi, useConfigFiles, useConfigFileVersions, useDeployTargets, type ConfigFile } from "../api";
import { useManifestCluster } from "@/lib/env/manifestCluster";
import { ContainerManifestsPane } from "../sections/ContainerManifestsPane";
import { languageOf, useEnvAccess } from "../util";
import s from "../config.module.css";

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
    if (cluster.loading) return <PageCard><BlockState title={M.clusterLoading} /></PageCard>;
    if (cluster.state !== "unknown") return <Navigate replace to={files} state={{ fromManifest: env }} />;
    return (
      <PageCard>
        <BlockState title={M.clusterError} action={
          <><Button onClick={cluster.retry}>{msg.common.retry}</Button> <Link to={files}>{F.sections.files}</Link></>
        } />
      </PageCard>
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
    <Notice type="error" action={<LinkButton onClick={cluster.retry}>{msg.common.retry}</LinkButton>}>{M.clusterError}</Notice>
  ) : location.state?.fromManifest === env ? (
    <Notice action={can("system.environment:read") && <Link to={`/console/admin/environments/${encodeURIComponent(env)}/k8s`}>{M.manageCluster}</Link>}>
      {cluster.state === "denied" ? M.clusterDenied : cluster.state === "disabled" ? M.clusterDisabled : M.clusterMissing}
    </Notice>
  ) : null;
  // 两个类别是不同的组件：切换时搜索词和新建抽屉随之重置。
  return section === "manifests"
    ? <ContainerManifestsPane key={env} env={env} canWrite={canWrite} head={head}
        canReadCatalog={can("delivery.project:read")} canReadParams={can("delivery.param:read")}
        namespace={cluster.namespace} failedTest={cluster.failedTest} />
    : <ConfigFileList env={env} canWrite={canWrite} head={head} />;
}

function ConfigFileList({ env, canWrite, head }: { env: string; canWrite: boolean; head: ReactNode }) {
  const { id } = useParams();
  const navigate = useNavigate();
  const files = useConfigFiles(env);
  const targets = useDeployTargets(env);
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);
  const all = useMemo(() => files.data?.items ?? [], [files.data]);
  const selected = all.find((f) => f.id === id);
  usePageCrumbs([selected && { label: selected.name }]);

  const targetName = (slug: string) => targets.data?.environments.find((t) => t.slug === slug)?.name ?? slug;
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
  else if (files.isLoading) right = null;
  else if (!all.length) {
    right = <EmptyState title={F.emptyTitle} description={F.emptyDesc} action={canWrite ? <Button type="primary" onClick={() => setCreating(true)}>{F.create}</Button> : undefined} />;
  } else if (!selected) {
    right = id ? <BlockState icon={<FileText size={40} strokeWidth={1.2} aria-hidden />} title={msg.shell.states.objectGone(F.listLabel)} /> : <BlockState icon={<FileText size={40} strokeWidth={1.2} aria-hidden />} title={F.pick} />;
  } else {
    right = <FileDetail key={selected.id} env={env} file={selected} targetName={targetName(selected.environment)} canWrite={canWrite} />;
  }

  return (
    <SplitCard>
      <Pane width="side">
        <SideList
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
        />
      </Pane>
      <Pane>{right}</Pane>
      {canWrite && (
        <CreateFileDrawer
          env={env}
          open={creating}
          targets={targets.data?.environments ?? []}
          onClose={() => setCreating(false)}
          onCreated={(f) => { setCreating(false); open(f); }}
        />
      )}
    </SplitCard>
  );
}

function FileDetail({ env, file, targetName, canWrite }: { env: string; file: ConfigFile; targetName: string; canWrite: boolean }) {
  const [sp, setSp] = useSearchParams();
  const versions = useConfigFileVersions(env, file.id);
  const { message } = App.useApp();
  const confirm = useConfirm();
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(file.content);
  const [reviewing, setReviewing] = useState(false);
  const [compare, setCompare] = useState<ConfigFile | null>(null);
  const dirty = editing && draft !== file.content;
  useUnsavedGuard(dirty);
  useEffect(() => {
    if (!editing) setDraft(file.content);
  }, [file.content, editing]);

  const revParam = Number(sp.get("rev")) || 0;
  const viewing = revParam && revParam !== file.version ? versions.data?.items.find((v) => v.version === revParam) : undefined;
  const lang = languageOf(file.name);

  const save = useAction((content: string) => fileApi.update(env, file.id, { expectedVersion: file.version, content }), {
    invalidate: [configKeys.files(env), configKeys.fileHistory(env, file.id)],
    errorToast: false,
    onSuccess: (r) => {
      void message.success(F.saved(r.version));
      setEditing(false);
      setReviewing(false);
      setSp((p) => { p.delete("rev"); return p; }, { replace: true });
    },
  });
  const conflict = isApiError(save.error) && save.error.status === 409;
  useEffect(() => {
    if (conflict) void versions.refetch();
  }, [conflict, versions]);

  const restore = (v: ConfigFile) =>
    void confirm({
      title: F.restoreTitle(v.version),
      content: F.restoreBody,
      okText: F.restore,
      onOk: () => save.mutateAsync(v.content),
    });

  return (
    <>
      <div className={s.paneHead}>
        <span className={s.paneTitle}>{file.name}</span>
        <Tag outline>{targetName}</Tag>
        <Tag>{F.revision(file.version)}</Tag>
        <div className={s.paneTools}>
          {canWrite && !editing && !viewing && (
            <Button icon={<Pencil size={16} aria-hidden />} onClick={() => { setDraft(file.content); setEditing(true); save.reset(); }}>{F.edit}</Button>
          )}
          {editing && (
            <>
              <Button onClick={() => { setEditing(false); setDraft(file.content); save.reset(); }} disabled={save.isPending}>{F.cancelEdit}</Button>
              <Button type="primary" disabled={!dirty} onClick={() => setReviewing(true)}>{F.save}</Button>
            </>
          )}
        </div>
      </div>
      <div className={s.paneBody}>
        {viewing && (
          <Notice type="info" action={<LinkButton onClick={() => setSp((p) => { p.delete("rev"); return p; }, { replace: true })}>{F.backCurrent}</LinkButton>}>
            {F.viewing(viewing.version)}
          </Notice>
        )}
        {conflict && <Notice type="warning">{F.conflict}</Notice>}
        <div className={s.editorFill}>
          {editing
            ? <CodeEditor value={draft} onChange={setDraft} language={lang} ariaLabel={file.name} fill onSave={() => dirty && setReviewing(true)} />
            : <CodeViewer value={viewing ? viewing.content : file.content} language={lang} ariaLabel={file.name} fill />}
        </div>
      </div>
      <div className={s.revList} aria-label={F.revisions}>
        {(versions.data?.items ?? []).map((v) => {
          const isCurrent = v.version === file.version;
          const on = viewing ? viewing.version === v.version : isCurrent;
          return (
            <div key={v.versionId} className={[s.revRow, on ? s.revOn : ""].join(" ")}>
              <span className={s.revName}>{F.revision(v.version)}</span>
              {isCurrent && <Tag>{F.current}</Tag>}
              {!isCurrent && (
                <span className={s.revActions}>
                  <LinkButton onClick={() => setSp((p) => { p.set("rev", String(v.version)); return p; }, { replace: true })}>{F.viewRevision}</LinkButton>
                  <LinkButton onClick={() => setCompare(v)}>{F.compare}</LinkButton>
                  {canWrite && !editing && <LinkButton onClick={() => restore(v)}>{F.restore}</LinkButton>}
                </span>
              )}
            </div>
          );
        })}
      </div>
      <FormModal
        open={reviewing}
        title={F.diffTitle}
        width={800}
        onClose={() => setReviewing(false)}
        onSubmit={() => save.mutate(draft)}
        submitting={save.isPending}
        submitText={F.save}
        error={save.error && !conflict ? errorText(save.error) : undefined}
      >
        <Notice type="info">{F.diffBody}</Notice>
        <DiffViewer before={file.content} after={draft} language={lang} />
      </FormModal>
      <FormModal open={!!compare} title={compare ? `${F.revision(compare.version)} · ${F.revision(file.version)}` : ""} width={800} onClose={() => setCompare(null)} onSubmit={() => setCompare(null)} readOnly>
        {compare && <DiffViewer before={compare.content} after={file.content} language={lang} />}
      </FormModal>
    </>
  );
}

interface NewFile {
  name: string;
  environment: string;
  content: string;
}

function CreateFileDrawer({ env, open, targets, onClose, onCreated }: { env: string; open: boolean; targets: { slug: string; name: string }[]; onClose: () => void; onCreated: (f: ConfigFile) => void }) {
  const [form] = Form.useForm<NewFile>();
  const [dirty, setDirty] = useState(false);
  const name = (Form.useWatch("name", form) as string | undefined) ?? "";
  const create = useAction((v: NewFile) => fileApi.create(env, { name: v.name.trim(), environment: v.environment, content: v.content }), {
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
        <Form.Item name="content" label={F.content} extra={F.sizeLimit} rules={[{ required: true, message: F.contentRequired }]}>
          <CodeEditor value="" language={languageOf(name)} ariaLabel={F.content} minHeight={320} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
