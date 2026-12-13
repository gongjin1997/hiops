// 配置文件 › 容器清单（DESIGN.md 7.10，P5-20 第 4 项 / B24）：按环境和服务维护容器清单修订、对比版本基线提议并采用或忽略。
// 左栏按服务列出，地址 config/files/manifests/{服务}；左栏顶部的类别切换由配置文件页传入。
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useNavigate, useParams } from "react-router";
import { App, Button, Form, Input } from "antd";
import { FileText, Pencil } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { CodeEditor, CodeViewer, DiffViewer } from "@/components/Code/Code";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal, useUnsavedGuard } from "@/components/Overlay/Forms";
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
import s from "../config.module.css";

const F = msg.config.files;
const M = F.manifests;

function statusTone(st: string): "success" | "warning" | "neutral" {
  if (st === "active") return "success";
  if (st === "pending") return "warning";
  return "neutral";
}

export function ContainerManifestsPane({ env, canWrite, head }: { env: string; canWrite: boolean; head: ReactNode }) {
  const { service } = useParams();
  const navigate = useNavigate();
  const list = useK8sManifests(env);
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);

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
        action={canWrite ? <Button type="primary" onClick={() => setCreating(true)}>{M.create}</Button> : undefined}
      />
    );
  } else if (!active) {
    right = <BlockState icon={<FileText size={40} strokeWidth={1.2} aria-hidden />} title={service ? msg.shell.states.objectGone(M.listLabel) : M.pick} />;
  } else {
    right = <ManifestServiceDetail key={active.serviceName} env={env} summary={active} canWrite={canWrite} />;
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
          create={canWrite ? { label: M.create, onClick: () => setCreating(true) } : undefined}
        />
      </Pane>
      <Pane>{right}</Pane>
      {canWrite && (
        <CreateManifestDrawer
          env={env}
          open={creating}
          onClose={() => setCreating(false)}
          onCreated={(svc) => {
            setCreating(false);
            open(svc);
          }}
        />
      )}
    </SplitCard>
  );
}

function ManifestServiceDetail({ env, summary, canWrite }: { env: string; summary: EnvK8sManifestSummary; canWrite: boolean }) {
  const revs = useK8sManifestRevisions(env, summary.serviceName);
  const { message } = App.useApp();
  const confirm = useConfirm();
  const activeContent = summary.activeRevision?.content ?? summary.latestPending?.content ?? "";
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(activeContent);
  const [reviewing, setReviewing] = useState(false);
  const [viewing, setViewing] = useState<K8sManifestRevision | null>(null);
  const [compare, setCompare] = useState<K8sManifestRevision | null>(null);

  const dirty = editing && draft !== activeContent;
  useUnsavedGuard(dirty);
  useEffect(() => {
    if (!editing) setDraft(activeContent);
  }, [activeContent, editing]);

  const invalidate = [configKeys.manifests(env), configKeys.manifestRevs(env, summary.serviceName)];
  const save = useAction((content: string) => k8sManifestApi.create(env, summary.serviceName, { content }), {
    invalidate,
    errorToast: false,
    onSuccess: (r) => {
      void message.success(M.saved(r.revision));
      setEditing(false);
      setReviewing(false);
      setViewing(null);
    },
  });
  const adopt = useAction((id: string) => k8sManifestApi.adopt(env, summary.serviceName, id), {
    invalidate,
    success: M.adopted,
    onSuccess: () => setViewing(null),
  });
  const ignore = useAction((id: string) => k8sManifestApi.ignore(env, summary.serviceName, id), {
    invalidate,
    success: M.ignored,
    onSuccess: () => setViewing(null),
  });

  const confirmAdopt = (r: K8sManifestRevision) =>
    void confirm({
      title: M.adoptTitle(r.revision),
      content: M.adoptBody,
      okText: M.adopt,
      onOk: () => adopt.mutateAsync(r.id),
    });

  const confirmIgnore = (r: K8sManifestRevision) =>
    void confirm({
      title: M.ignoreTitle(r.revision),
      content: M.ignoreBody,
      okText: M.ignore,
      onOk: () => ignore.mutateAsync(r.id),
    });

  const currentRev = viewing ?? summary.activeRevision ?? summary.latestPending;

  return (
    <>
      <div className={s.paneHead}>
        <span className={s.paneTitle}>{summary.serviceName}</span>
        {summary.activeRevision && <Tag>{M.revLabel(summary.activeRevision.revision)}</Tag>}
        {summary.pendingCount > 0 && <StatusDot tone="warning">{M.pendingBadge(summary.pendingCount)}</StatusDot>}
        <div className={s.paneTools}>
          {canWrite && !editing && !viewing && (
            <Button icon={<Pencil size={16} aria-hidden />} onClick={() => { setDraft(activeContent); setEditing(true); save.reset(); }}>
              {F.edit}
            </Button>
          )}
          {editing && (
            <>
              <Button onClick={() => { setEditing(false); setDraft(activeContent); save.reset(); }} disabled={save.isPending}>
                {F.cancelEdit}
              </Button>
              <Button type="primary" disabled={!dirty} onClick={() => setReviewing(true)}>
                {F.save}
              </Button>
            </>
          )}
        </div>
      </div>
      <div className={s.paneBody}>
        {summary.pendingCount > 0 && <Notice type="warning">{M.pendingNotice(summary.pendingCount)}</Notice>}
        {viewing && (
          <Notice type="info" action={<LinkButton onClick={() => setViewing(null)}>{F.backCurrent}</LinkButton>}>
            {M.revLabel(viewing.revision)}
          </Notice>
        )}
        <div className={s.editorFill}>
          {editing ? (
            <CodeEditor value={draft} onChange={setDraft} language="yaml" ariaLabel={summary.serviceName} fill onSave={() => dirty && setReviewing(true)} />
          ) : (
            <CodeViewer value={currentRev?.content ?? ""} language="yaml" ariaLabel={summary.serviceName} fill />
          )}
        </div>
      </div>
      <div className={s.revList} aria-label={F.revisions}>
        {(revs.data?.items ?? []).map((r) => {
          const isActive = r.status === "active";
          const on = currentRev?.id === r.id;
          return (
            <div key={r.id} className={[s.revRow, on ? s.revOn : ""].join(" ")}>
              <span className={s.revName}>{M.revLabel(r.revision)}</span>
              <StatusDot tone={statusTone(r.status)}>{M.status[r.status] ?? r.status}</StatusDot>
              <Tag outline>{M.source[r.sourceKind] ?? r.sourceKind}</Tag>
              {!isActive && (
                <span className={s.revActions}>
                  <LinkButton onClick={() => setViewing(r)}>{F.viewRevision}</LinkButton>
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
      </div>
      <FormModal
        open={reviewing}
        title={F.diffTitle}
        width={800}
        onClose={() => setReviewing(false)}
        onSubmit={() => save.mutate(draft)}
        submitting={save.isPending}
        submitText={F.save}
        error={save.error ? errorText(save.error) : undefined}
      >
        <Notice type="info">{F.diffBody}</Notice>
        <DiffViewer before={activeContent} after={draft} language="yaml" />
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

function CreateManifestDrawer({ env, open, onClose, onCreated }: { env: string; open: boolean; onClose: () => void; onCreated: (svc: string) => void }) {
  const [form] = Form.useForm<NewManifestInput>();
  const [dirty, setDirty] = useState(false);
  const create = useAction(
    (v: NewManifestInput) => k8sManifestApi.create(env, v.serviceName.trim(), { content: v.content, summary: v.summary?.trim() }),
    {
      invalidate: [configKeys.manifests(env)],
      errorToast: false,
      onSuccess: (r) => {
        form.resetFields();
        setDirty(false);
        onCreated(r.serviceName);
      },
    },
  );
  return (
    <FormDrawer
      open={open}
      title={M.create}
      onClose={() => { form.resetFields(); setDirty(false); create.reset(); onClose(); }}
      onSubmit={() => form.submit()}
      submitting={create.isPending}
      submitText={msg.config.itemForm.create}
      error={create.error ? errorText(create.error) : undefined}
      dirty={dirty}
    >
      <Form form={form} layout="vertical" initialValues={{ content: "" }} onFinish={(v) => create.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item name="serviceName" label={M.serviceName} rules={[{ required: true, whitespace: true, message: M.serviceRequired }]}>
          <Input placeholder={M.servicePlaceholder} maxLength={128} autoFocus spellCheck={false} />
        </Form.Item>
        <Form.Item name="summary" label={M.summary}>
          <Input placeholder={M.summaryPlaceholder} maxLength={256} />
        </Form.Item>
        <Form.Item name="content" label={F.content} extra={M.contentHint} rules={[{ required: true, message: F.contentRequired }]}>
          <CodeEditor value="" language="yaml" ariaLabel={F.content} minHeight={320} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
