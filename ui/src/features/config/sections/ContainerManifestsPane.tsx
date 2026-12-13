// 配置文件 › 容器清单（DESIGN.md 7.10，P5-20 第 4 项 / B24）：按环境和服务维护容器清单修订、对比版本基线提议并采用或忽略。
// 左栏按服务列出，地址 config/files/manifests/{服务}；左栏顶部的类别切换由配置文件页传入。
import { useMemo, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { App, Button, Form, Input, Select } from "antd";
import { FileText, Pencil } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { CodeEditor, CodeViewer, DiffViewer } from "@/components/Code/Code";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal, useCloseGuard, useUnsavedGuard } from "@/components/Overlay/Forms";
import { SideList } from "@/components/SideList/SideList";
import { BlockState, EmptyState, ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { envHref } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { errorText, useAction } from "@/lib/query/action";
import {
  configKeys,
  k8sManifestApi,
  useK8sManifestRevisions,
  useK8sManifests,
  type EnvK8sManifestSummary,
  type K8sManifestRevision,
} from "../api";
import { isApiError } from "@/lib/request/errors";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { useManifestCatalog } from "../manifestCatalog";
import { ManifestPreviewPane } from "./ManifestPreview";
import s from "../config.module.css";

const F = msg.config.files;
const M = F.manifests;

function statusTone(st: string): "success" | "warning" | "neutral" {
  if (st === "active") return "success";
  if (st === "pending") return "warning";
  return "neutral";
}

interface ManifestAccess {
  env: string;
  canWrite: boolean;
  canReadCatalog: boolean;
  canReadParams: boolean;
  namespace: string;
  failedTest: boolean;
}

export function ContainerManifestsPane({ head, ...access }: ManifestAccess & { head: ReactNode }) {
  const { env, canWrite, canReadCatalog } = access;
  const { service } = useParams();
  const navigate = useNavigate();
  const list = useK8sManifests(env);
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);
  const canCreate = canWrite && canReadCatalog && !!list.data && !list.error;

  const all = useMemo(() => list.data?.items ?? [], [list.data]);
  const filtered = useMemo(() => {
    const kw = q.trim().toLowerCase();
    return all.filter((item) => !kw || item.serviceName.toLowerCase().includes(kw));
  }, [all, q]);
  const active = all.find((x) => x.serviceName === service);
  usePageCrumbs([
    { label: M.listLabel, to: active ? envHref(env, "config/files/manifests") : undefined },
    active && { label: active.serviceName },
  ]);
  const open = (svc: string) => navigate(envHref(env, `config/files/manifests/${encodeURIComponent(svc)}`));

  let right;
  if (list.error) right = <ErrorState error={list.error} onRetry={() => void list.refetch()} />;
  else if (list.isLoading) right = null;
  else if (!all.length) {
    right = (
      <EmptyState
        title={M.emptyTitle}
        description={M.emptyDesc}
        action={canCreate ? <Button type="primary" onClick={() => setCreating(true)}>{M.create}</Button> : undefined}
      />
    );
  } else if (!active) {
    right = <BlockState icon={<FileText size={40} strokeWidth={1.2} aria-hidden />} title={service ? msg.shell.states.objectGone(M.listLabel) : M.pick} />;
  } else {
    right = <ManifestServiceDetail key={active.serviceName} {...access} summary={active} />;
  }

  return (
    <SplitCard>
      <Pane width="side">
        <SideList
          label={M.listLabel}
          head={head}
          search={{ value: q, onChange: setQ, placeholder: M.search }}
          groups={
            filtered.length > 0
              ? [{
                  items: filtered.map((item) => ({
                    key: item.serviceName,
                    label: item.serviceName,
                    count: item.pendingCount > 0 ? M.pendingBadge(item.pendingCount) : item.activeRevision ? M.revLabel(item.activeRevision.revision) : undefined,
                    title: item.serviceName,
                  })),
                }]
              : []
          }
          selected={active?.serviceName}
          onSelect={open}
          empty={list.isLoading ? undefined : all.length > 0 ? M.noMatch : M.emptyTitle}
          create={canCreate ? { label: M.create, onClick: () => setCreating(true) } : undefined}
        />
      </Pane>
      <Pane>{right}</Pane>
      {canCreate && creating && (
        <CreateManifestDrawer
          env={env}
          existing={all}
          onClose={() => setCreating(false)}
          onCreated={(svc) => {
            setCreating(false);
            setQ("");
            open(svc);
          }}
        />
      )}
    </SplitCard>
  );
}

function ManifestServiceDetail({ env, summary, canWrite, canReadCatalog, canReadParams, namespace, failedTest }: ManifestAccess & { summary: EnvK8sManifestSummary }) {
  const revs = useK8sManifestRevisions(env, summary.serviceName);
  const { message } = App.useApp();
  const confirm = useConfirm();
  const activeContent = summary.activeRevision?.content ?? summary.latestPending?.content ?? "";
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const [reviewing, setReviewing] = useState(false);
  const [tab, setTab] = useState("content");
  const [sp, setSp] = useSearchParams();
  const revId = sp.get("rev");
  const revisions = revs.data?.items ?? [];
  const viewing = revisions.find((r) => r.id === revId);
  const setViewing = (r: K8sManifestRevision | null) => setSp((p) => {
    if (r && r.id !== summary.activeRevision?.id) p.set("rev", r.id);
    else p.delete("rev");
    return p;
  }, { replace: true });
  const [compare, setCompare] = useState<K8sManifestRevision | null>(null);

  const dirty = editing && draft !== activeContent;
  useUnsavedGuard(dirty);
  const cancelEdit = useCloseGuard(dirty, () => { setEditing(false); setDraft(""); save.reset(); });
  const masked = containsMask(draft);
  const canSave = dirty && !masked && !!draft.trim();

  const invalidate = [configKeys.manifests(env), configKeys.manifestRevs(env, summary.serviceName)];
  const save = useAction(() => k8sManifestApi.create(env, summary.serviceName, { content: draft }), {
    invalidate,
    errorToast: false,
    onSuccess: (r) => {
      void message.success(M.saved(r.revision));
      setEditing(false);
      setDraft("");
      setReviewing(false);
      setViewing(null);
    },
  });
  const adopt = useAction((id: string) => k8sManifestApi.adopt(env, summary.serviceName, id), {
    invalidate,
    success: M.adopted,
    onSuccess: () => { setViewing(null); setTab("content"); },
  });
  const ignore = useAction((id: string) => k8sManifestApi.ignore(env, summary.serviceName, id), {
    invalidate,
    success: M.ignored,
    onSuccess: () => { setViewing(null); setTab("content"); },
  });

  const confirmAdopt = (r: K8sManifestRevision) =>
    void confirm({
      title: M.adoptTitle(r.revision),
      content: `${summary.serviceName} · ${M.revLabel(r.revision)} · ${M.adoptBody}`,
      okText: M.adopt,
      onOk: () => adopt.mutateAsync(r.id),
    });

  const confirmIgnore = (r: K8sManifestRevision) =>
    void confirm({
      title: M.ignoreTitle(r.revision),
      content: `${summary.serviceName} · ${M.revLabel(r.revision)} · ${M.ignoreBody}`,
      okText: M.ignore,
      onOk: () => ignore.mutateAsync(r.id),
    });

  const currentRev = viewing ?? summary.activeRevision ?? summary.latestPending ?? revisions[0];
  if (revs.error) return <ErrorState error={revs.error} onRetry={() => void revs.refetch()} />;
  if (revs.isLoading) return <BlockState title={M.revision} />;
  if (!currentRev || (revId && !viewing)) return (
    <BlockState title={M.noRevision} action={<Button onClick={() => setViewing(null)}>{F.backCurrent}</Button>} />
  );

  return (
    <>
      <div className={s.paneHead}>
        <span className={s.paneTitle}>{summary.serviceName}</span>
        <Tag>{M.revLabel(currentRev.revision)} · {M.status[currentRev.status]}</Tag>
        {summary.pendingCount > 0 && <StatusDot tone="warning">{M.pendingBadge(summary.pendingCount)}</StatusDot>}
        <div className={s.paneTools}>
          {canWrite && !editing && !viewing && tab === "content" && (
            <Button icon={<Pencil size={16} aria-hidden />} onClick={() => { setDraft(activeContent); setEditing(true); save.reset(); }}>
              {F.edit}
            </Button>
          )}
          {editing && (
            <>
              <Button onClick={() => void cancelEdit()} disabled={save.isPending}>
                {F.cancelEdit}
              </Button>
              <Button type="primary" disabled={!canSave} onClick={() => setReviewing(true)}>
                {F.save}
              </Button>
            </>
          )}
        </div>
      </div>
      {!editing && (
        <LocalTabs label={M.listLabel} active={tab} onChange={setTab} items={[
          { key: "content", label: M.content },
          { key: "preview", label: M.preview },
          { key: "history", label: F.revisions, count: revisions.length },
        ]} />
      )}
      {tab === "preview" && (canReadCatalog && canReadParams ? (
        <ManifestPreviewPane key={currentRev.id} env={env} revision={currentRev} revisions={revisions}
          onSelect={setViewing} namespace={namespace} failedTest={failedTest} />
      ) : <BlockState title={M.noPreview} />)}
      {tab === "content" && <div className={s.paneBody}>
        {editing && masked && <Notice type="warning">{M.reenter}</Notice>}
        {summary.pendingCount > 0 && <Notice type="warning">{M.pendingNotice(summary.pendingCount)}</Notice>}
        {viewing && (
          <Notice type="info" action={<LinkButton onClick={() => setViewing(null)}>{F.backCurrent}</LinkButton>}>
            {M.revLabel(viewing.revision)}
          </Notice>
        )}
        <div className={s.editorFill}>
          {editing ? (
            <CodeEditor value={draft} onChange={setDraft} language="yaml" ariaLabel={summary.serviceName} fill onSave={() => canSave && setReviewing(true)} />
          ) : (
            <CodeViewer value={currentRev?.content ?? ""} language="yaml" ariaLabel={summary.serviceName} fill />
          )}
        </div>
      </div>}
      {tab === "history" && <div className={s.paneBody} aria-label={F.revisions}>
        {revisions.map((r) => {
          const isActive = r.status === "active";
          const on = currentRev?.id === r.id;
          return (
            <div key={r.id} className={[s.revRow, on ? s.revOn : ""].join(" ")}>
              <span className={s.revName}>{M.revLabel(r.revision)}</span>
              <StatusDot tone={statusTone(r.status)}>{M.status[r.status] ?? r.status}</StatusDot>
              <Tag outline>{M.source[r.sourceKind] ?? r.sourceKind}</Tag>
              {r.sourceVersion && <span className={s.paneTitle} title={r.sourceVersion}>{r.sourceVersion}</span>}
              {!isActive && (
                <span className={s.revActions}>
                  <LinkButton onClick={() => { setViewing(r); setTab("content"); }}>{F.viewRevision}</LinkButton>
                  {summary.activeRevision && <LinkButton onClick={() => setCompare(r)}>{F.compare}</LinkButton>}
                  {canWrite && !editing && r.status !== "ignored" && (
                    <LinkButton onClick={() => confirmAdopt(r)}>{M.adopt}</LinkButton>
                  )}
                  {canWrite && !editing && r.status === "pending" && (
                    <LinkButton onClick={() => confirmIgnore(r)}>{M.ignore}</LinkButton>
                  )}
                </span>
              )}
            </div>
          );
        })}
      </div>}
      <FormModal
        open={reviewing}
        title={F.diffTitle}
        width={800}
        onClose={() => setReviewing(false)}
        onSubmit={() => canSave && save.mutate()}
        submitting={save.isPending}
        submitText={F.save}
        error={save.error ? manifestError(save.error) : undefined}
      >
        {draft.includes("Secret") ? <Notice type="warning">{M.secretReview}</Notice> : (
          <><Notice type="info">{F.diffBody}</Notice><DiffViewer before={activeContent} after={draft} language="yaml" /></>
        )}
      </FormModal>
      <FormModal
        open={!!compare}
        title={compare && summary.activeRevision ? `${M.revLabel(summary.activeRevision.revision)} · ${M.revLabel(compare.revision)}` : ""}
        width={800}
        onClose={() => setCompare(null)}
        onSubmit={() => setCompare(null)}
        readOnly
      >
        {compare && summary.activeRevision && <DiffViewer before={summary.activeRevision.content} after={compare.content} language="yaml" />}
      </FormModal>
    </>
  );
}

interface NewManifestInput {
  serviceName: string;
  summary?: string;
  content: string;
}

// Secret 由服务端投影为脱敏标记。前端阻止直接回写，完整 YAML 仍由保存接口校验。
function containsMask(content: string) {
  return content.trim() === M.mask || (content.includes("Secret") && content.includes(M.mask));
}

function manifestError(error: unknown) {
  return (isApiError(error) && error.fieldErrors.map((f) => f.message).join(" · ")) || errorText(error);
}

interface CreateProps {
  env: string;
  existing: EnvK8sManifestSummary[];
  onClose: () => void;
  onCreated: (svc: string) => void;
}

function CreateManifestDrawer({ env, existing, onClose, onCreated }: CreateProps) {
  const [form] = Form.useForm<NewManifestInput>();
  const [dirty, setDirty] = useState(false);
  const [version, setVersion] = useState("");
  const catalog = useManifestCatalog(env, version);
  const chosen = Form.useWatch("serviceName", form);
  const duplicate = existing.some((item) => item.serviceName === chosen);
  const goToExisting = useCloseGuard(dirty, () => onCreated(chosen));
  const [formError, setFormError] = useState("");
  const create = useAction(
    () => {
      const v = form.getFieldsValue();
      return k8sManifestApi.create(env, v.serviceName, { content: v.content, summary: v.summary?.trim() });
    },
    {
      invalidate: [configKeys.manifests(env)],
      errorToast: false,
      onSuccess: (r) => onCreated(r.serviceName),
    },
  );
  const submit = async () => {
    try {
      await create.mutateAsync();
    } catch (err) {
      if (!isApiError(err)) { setFormError(errorText(err)); return; }
      const fields: { name: keyof NewManifestInput; errors: string[] }[] = [];
      for (const { field, message } of err.fieldErrors) {
        const name = field === "service" ? "serviceName" : field;
        if (name === "serviceName" || name === "content" || name === "summary") fields.push({ name, errors: [message] });
      }
      form.setFields(fields);
      if (fields[0]) form.scrollToField(fields[0].name, { block: "center" });
      else setFormError(manifestError(err));
      if (fields.some((f) => f.name === "serviceName")) catalog.retry();
    }
  };
  return (
    <FormDrawer
      open
      title={M.create}
      onClose={() => { if (!create.isPending) onClose(); }}
      onSubmit={() => form.submit()}
      submitting={create.isPending}
      submitText={msg.config.itemForm.create}
      error={formError}
      dirty={dirty}
    >
      <Form form={form} layout="vertical" disabled={create.isPending} scrollToFirstError
        initialValues={{ content: "" }} onFinish={submit} onValuesChange={() => { setDirty(true); setFormError(""); }}>
        <Form.Item label={M.version} required extra={M.versionHint}>
          <Select aria-label={M.version} value={catalog.selected?.id} showSearch={{ optionFilterProp: "label" }}
            placeholder={M.chooseVersion} loading={catalog.loading} options={catalog.options}
            onChange={(id) => { setVersion(id); form.resetFields(["serviceName"]); setFormError(""); }} />
        </Form.Item>
        {catalog.error ? <ErrorState error={catalog.error} onRetry={catalog.retry} />
          : !catalog.loading && !catalog.services.length && (
            <Notice action={<Link to={envHref(env, "delivery/service-catalog")}>{M.catalog}</Link>}>
              {catalog.options.length ? M.noService : M.noVersion}
            </Notice>
          )}
        <Form.Item name="serviceName" label={M.serviceName} rules={[
          { required: true, message: M.serviceRequired },
          { validator: (_, name) => {
            if (name && !catalog.services.includes(name)) return Promise.reject(new Error(M.invalidService));
            if (existing.some((item) => item.serviceName === name)) return Promise.reject(new Error(M.duplicate));
            return Promise.resolve();
          } },
        ]} extra={duplicate && <LinkButton onClick={() => void goToExisting()}>{M.openExisting}</LinkButton>}>
          <Select showSearch={{ optionFilterProp: "label" }} placeholder={M.servicePlaceholder}
            loading={catalog.loading} disabled={create.isPending || !catalog.services.length}
            options={catalog.services.map((name) => ({ label: name, value: name }))} />
        </Form.Item>
        <Form.Item name="summary" label={M.summary}>
          <Input placeholder={M.summaryPlaceholder} maxLength={256} />
        </Form.Item>
        <Form.Item name="content" label={F.content} extra={M.contentHint} rules={[
          { required: true, whitespace: true, message: F.contentRequired },
          { validator: (_, v: string) => containsMask(v ?? "") ? Promise.reject(new Error(M.reenter)) : Promise.resolve() },
        ]}>
          <CodeEditor value="" language="yaml" ariaLabel={F.content} minHeight={320} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
