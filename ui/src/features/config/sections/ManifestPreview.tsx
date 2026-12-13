import { useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router";
import { Button, Input, Select } from "antd";
import type { ManifestPreview, ManifestPreviewRequest } from "@/api/schema";
import { CodeViewer } from "@/components/Code/Code";
import { CopyText, Mono, PathText } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { FormModal } from "@/components/Overlay/Forms";
import { ErrorState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { msg } from "@/i18n";
import { envHref } from "@/lib/env";
import { isApiError } from "@/lib/request/errors";
import { k8sManifestApi, type K8sManifestRevision } from "../api";
import { useManifestCatalog, useManifestProjects } from "../manifestCatalog";
import s from "./manifestPreview.module.css";

const M = msg.config.files.manifests;

interface PreviewProps {
  env: string;
  revision: K8sManifestRevision;
  revisions: K8sManifestRevision[];
  onSelect: (r: K8sManifestRevision) => void;
  namespace: string;
  failedTest: boolean;
}

export function ManifestPreviewPane({ env, revision, revisions, onSelect, namespace, failedTest }: PreviewProps) {
  const [version, setVersion] = useState("");
  const [params, setParams] = useState("current");
  const [ns, setNS] = useState("");
  const catalog = useManifestCatalog(env, version, revision.sourceVersionId);
  const projects = useManifestProjects(env);
  const snapshots = (projects.data ?? []).flatMap((p) =>
    p.envId === env && p.product === catalog.selected?.product && p.paramSnapshotId
      ? [{ value: p.paramSnapshotId, label: M.snapshot(p.name) }] : []);
  const paramsRef = snapshots.some((p) => p.value === params) ? params : "current";
  const versionId = catalog.selected?.id ?? "";
  const input: ManifestPreviewRequest = {
    revisionId: revision.id, versionId, paramsRef, ...(ns.trim() && { namespace: ns.trim() }),
  };
  const mismatch = !catalog.loading && !catalog.error && !catalog.services.includes(revision.serviceName);
  const err = catalog.error || projects.error;
  const pending = catalog.loading || projects.isLoading;
  const [result, setResult] = useState<ManifestPreview>();
  const [error, setError] = useState<unknown>();
  const [running, setRunning] = useState(false);
  const controller = useRef<AbortController | null>(null);
  const signature = JSON.stringify([env, revision.serviceName, input, ns, namespace, !!err, mismatch]);
  // 请求只属于这组输入。切换再切回也不能复用先前结果。
  useLayoutEffect(() => {
    setResult(undefined);
    setError(undefined);
    setRunning(false);
    return () => controller.current?.abort();
  }, [signature]);
  const run = async () => {
    controller.current?.abort();
    const c = new AbortController();
    controller.current = c;
    setRunning(true);
    setResult(undefined);
    setError(undefined);
    try {
      const data = await k8sManifestApi.preview(env, revision.serviceName, input, c.signal);
      if (!/^[0-9a-f]{64}$/.test(data.renderDigest)) throw new Error(M.invalidResult);
      if (!c.signal.aborted) setResult(data);
    } catch (e) {
      if (!c.signal.aborted) setError(e);
    } finally {
      if (!c.signal.aborted) setRunning(false);
    }
  };
  const fieldStatus = (field: string) => isApiError(error) && error.fieldErrors.some((f) => f.field === field) ? "error" : undefined;
  return (
    <>
      <div className={s.controls}>
        <label>{M.revision}
          <Select aria-label={M.revision} value={revision.id} status={fieldStatus("revisionId")}
            options={revisions.map((r) => ({ value: r.id, label: `${M.revLabel(r.revision)} · ${M.status[r.status]}` }))}
            onChange={(id) => { const r = revisions.find((item) => item.id === id); if (r) onSelect(r); }} />
        </label>
        <label>{M.version}
          <Select aria-label={M.version} value={versionId || undefined} status={fieldStatus("versionId")}
            showSearch={{ optionFilterProp: "label" }} loading={catalog.loading}
            options={catalog.options} placeholder={M.chooseVersion}
            onChange={(id) => { setVersion(id); setParams("current"); }} />
        </label>
        <label>{M.parameters}
          <Select aria-label={M.parameters} value={paramsRef} status={fieldStatus("paramsRef")}
            showSearch={{ optionFilterProp: "label" }} loading={projects.isLoading}
            options={[{ value: "current", label: M.current }, ...snapshots]} onChange={setParams} />
        </label>
        <label>{M.namespace}
          <Input aria-label={M.namespace} value={ns} placeholder={namespace || M.namespaceDefault}
            maxLength={63} status={fieldStatus("namespace")} onChange={(e) => setNS(e.target.value)} />
        </label>
        <Button type="primary" aria-label={M.previewStart} loading={running} disabled={pending || !!err || mismatch || !versionId} onClick={() => void run()}>
          {M.previewStart}
        </Button>
      </div>
      <div className={s.scroll}>
        {failedTest && <Notice type="warning">{M.clusterFailed}</Notice>}
        {err ? <ErrorState error={err} onRetry={catalog.error ? catalog.retry : () => void projects.refetch()} />
          : mismatch ? <Notice type="warning">{catalog.options.length ? M.wrongVersion : M.noVersion}</Notice>
          : error ? <PreviewError env={env} error={error} />
          : result ? <Objects data={result} />
          : <div role="status" className={s.hint}>{running ? M.previewBusy : M.previewHint}</div>}
      </div>
      {result && !err && !mismatch && <Digest data={result} />}
    </>
  );
}

function PreviewError({ env, error }: { env: string; error: unknown }) {
  if (!isApiError(error) || error.status !== 422) return <ErrorState error={error} />;
  const missing = error.details.missingParameters;
  if (!Array.isArray(missing) || !missing.length) {
    return <Notice type="error">{error.fieldErrors.map((f) => f.message).join(" · ") || error.message}</Notice>;
  }
  // 含 Secret 的修订回读时会重新排版，始终标出原文行列，不把位置套用到脱敏文本。
  return (
    <Notice type="error" title={error.message} action={<Link to={envHref(env, "delivery/params")}>{M.editParameters}</Link>}>
      {missing.map(({ name, line, column }) => (
        <div key={`${line}-${column}`}><strong className={s.missing}><Mono>{`\${${name}}`}</Mono></strong> · {M.missing(line, column)}</div>
      ))}
    </Notice>
  );
}

function Objects({ data }: { data: ManifestPreview }) {
  const spec = Object.entries(data.effectiveSpec).filter(([, v]) => typeof v === "string");
  return (
    <>
      <div className={s.summary}>
        <strong>{M.objectCount(data.objects.length)}</strong>
        {!!spec.length && <span>{M.spec} <Mono>{spec.map(([k, v]) => `${k}=${v}`).join(" · ")}</Mono></span>}
      </div>
      {!!data.warnings.length && <Notice type="warning">{M.warningCount(data.warnings.length)}</Notice>}
      <table className={s.objects} aria-label={M.objectCount(data.objects.length)}>
        <thead><tr><th>{M.kind}</th><th>{M.objectName} / {M.namespace}</th><th>{M.replicas}</th><th>{M.images}</th></tr></thead>
        <tbody>
          {data.objects.map((obj, index) => (
            <tr key={index}>
              <td>{obj.kind}</td>
              <td>{obj.name}<div className={s.hint}>{obj.namespace || msg.common.empty}</div></td>
              <td>{obj.replicas ?? msg.common.empty}</td>
              <td>{obj.images.length ? obj.images.map((image, i) => {
                const warning = data.warnings.find((w) => w.objectIndex === index && w.imageIndex === i);
                return (
                  <div className={s.image} key={i}>
                    <PathText value={image} />
                    {warning && <div title={warning.message}><StatusDot tone="warning">
                      {warning.code === "IMAGE_ARTIFACT_UNMATCHED" ? M.unmatched : warning.message}
                    </StatusDot></div>}
                  </div>
                );
              }) : msg.common.empty}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}

function Digest({ data }: { data: ManifestPreview }) {
  const [open, setOpen] = useState(false);
  return (
    <div className={s.digest}>
      <strong>{M.digest}</strong>
      <CopyText value={data.renderDigest} head={24} tail={12} />
      <Button onClick={() => setOpen(true)}>{M.yaml}</Button>
      <FormModal open={open} title={M.yaml} width={800} readOnly onClose={() => setOpen(false)} onSubmit={() => setOpen(false)}>
        <div className={s.viewer}><CodeViewer value={data.redactedContent} language="yaml" ariaLabel={M.yaml} fill /></div>
      </FormModal>
    </div>
  );
}
