import { useEffect, useMemo, useRef, useState } from "react";
import { App, Button, Modal, Pagination } from "antd";
import { useQueryClient } from "@tanstack/react-query";
import { Download, Upload } from "lucide-react";
import { DataTable, LOADED } from "@/components/DataTable/DataTable";
import { Bytes, Mono } from "@/components/Display/Display";
import { HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { Tag } from "@/components/Status/Status";
import { msg } from "@/i18n";
import { newIdempotencyKey } from "@/lib/request/client";
import { deliveryKeys } from "../api";
import { importParameters, refusal, type Refusal } from "./api";
import { count, fileLimit, readLocalFile, sample, type FileFormat } from "./file";
import { conflicts, parseParameters, type Batch, type Existing, type ParamKind } from "./validate";
import L from "./messages.json";
import s from "./paramImport.module.css";

const P = msg.delivery.params;
const pageSize = 10;

function Preview({ batch, kind, format }: { batch: Batch; kind: ParamKind; format: FileFormat }) {
  const [page, setPage] = useState(1);
  const offset = (page - 1) * pageSize;
  const all = batch.items.filter(r => r.appid === "ALL").length;
  const rows = batch.items.slice(offset, offset + pageSize).map((r, i) => ({
    source: batch.locations[offset + i], key: r.key, mapping: r.mapping,
    scope: r.appid === "ALL" ? P.scopeAllEnvs : P.scopeCurrentEnv,
    protection: r.sensitive ? L.encrypted : L.plain, masked: r.value ? L.mask : L.emptyValue,
  }));
  return (
    <VStack gap={8}>
      <SectionTitle extra={<span role="status">{count(L.count, batch.items.length)} · {count(L.all, all)}</span>}>
        {L.preview}
      </SectionTitle>
      <Notice type="warning">{kind === "global" ? L.replaceGlobal : L.replaceService}{L.overwrite}</Notice>
      <DataTable ariaLabel={L.preview} query={LOADED} data={rows} inset noFoot density="compact"
        rowKey={r => r.source} empty={{ title: L.empty }} columns={[
          { key: "source", title: format === "csv" ? L.line : L.index, dataIndex: "source", width: 104 },
          { key: "key", title: P.paramKey, ellipsis: false, render: (_, r) => <Mono>{r.key}</Mono> },
          ...(kind === "service" ? [{ key: "mapping", title: P.paramMapping, ellipsis: false, dataIndex: "mapping" as const }] : []),
          { key: "scope", title: P.paramScopeApp, dataIndex: "scope", width: 100 },
          { key: "protection", title: P.paramSensitive, width: 96, render: (_, r) => <Tag>{r.protection}</Tag> },
          { key: "masked", title: P.value, width: 104, dataIndex: "masked" },
        ]} />
      <Pagination size="small" current={page} onChange={setPage} total={batch.items.length}
        pageSize={pageSize} showSizeChanger={false} hideOnSinglePage />
    </VStack>
  );
}

function Issues({ title, issues }: { title: string; issues?: string[] }) {
  const [page, setPage] = useState(1);
  const summary = useRef<HTMLElement>(null);
  useEffect(() => { summary.current?.focus(); }, [title, issues]);
  const rows = issues ?? [];
  const current = Math.min(page, Math.max(1, Math.ceil(rows.length / pageSize)));
  return (
    <Notice type="error">
      <VStack gap={4}>
        <strong ref={summary} tabIndex={-1}>{title}</strong>
        {rows.slice((current - 1) * pageSize, current * pageSize).map((issue, i) => <span key={i}>{issue}</span>)}
        <Pagination size="small" current={current} onChange={setPage} total={rows.length}
          pageSize={pageSize} showSizeChanger={false} hideOnSinglePage />
      </VStack>
    </Notice>
  );
}

interface Props {
  env: string;
  kind: ParamKind;
  existing?: Existing[];
  unavailable: boolean;
  onImported: () => void;
}

export function ParamImport({ env, kind, existing, unavailable, onImported }: Props) {
  const { message } = App.useApp();
  const client = useQueryClient();
  const [open, setOpen] = useState(false);
  const [reading, setReading] = useState(false);
  const [pending, setPending] = useState(false);
  const [draft, setDraft] = useState<{ batch: Batch; format: FileFormat; key: string; name: string; size: number }>();
  const [errors, setErrors] = useState<string[]>([]);
  const [failure, setFailure] = useState<Refusal>();
  const input = useRef<HTMLInputElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const choose = useRef<HTMLButtonElement>(null);
  const task = useRef<AbortController | null>(null);
  const locked = useRef(false);
  useEffect(() => () => task.current?.abort(), []);

  const issues = useMemo(() => draft && existing ? conflicts(draft.batch, existing) : errors, [draft, existing, errors]);
  const confirmLabel = failure?.retry ? L.retry : L.submit;
  const ready = open && draft && !reading && !pending && existing && !unavailable && !issues.length && (!failure || failure.retry);

  function reset() {
    task.current?.abort();
    task.current = null;
    setDraft(undefined);
    setFailure(undefined);
    setErrors([]);
    setReading(false);
  }

  function close() {
    if (locked.current) return;
    reset();
    setOpen(false);
  }

  async function select(file: File) {
    if (locked.current || !open) return;
    reset();
    const format = file.name.split(".").pop()?.toLowerCase();
    if (!file.name.includes(".") || (format !== "csv" && format !== "json")) return setErrors([L.format]);
    if (file.size > fileLimit) return setErrors([L.fileSize]);
    const controller = new AbortController();
    task.current = controller;
    setReading(true);
    try {
      const text = await readLocalFile(file, controller.signal);
      if (controller.signal.aborted) return;
      const parsed = parseParameters(text, format, env, kind);
      if (parsed.batch) setDraft({ batch: parsed.batch, format, key: newIdempotencyKey(), name: file.name, size: file.size });
      else setErrors(parsed.issues);
    } catch {
      if (!controller.signal.aborted) setErrors([L.unreadable]);
    } finally {
      if (!controller.signal.aborted) setReading(false);
    }
  }

  async function submit() {
    if (!ready || !draft || locked.current) return;
    locked.current = true;
    const controller = new AbortController();
    task.current = controller;
    setPending(true);
    setFailure(undefined);
    // Keep values out of React Query's mutation cache. Invalidate only the submitted environment.
    const refresh = () => Promise.all([
      client.invalidateQueries({ queryKey: kind === "global" ? deliveryKeys.globalParams(env) : deliveryKeys.serviceParams(env) }),
      client.invalidateQueries({ queryKey: [env, "delivery", "param-history"] }),
    ]);
    try {
      const n = await importParameters(env, kind, draft.batch, draft.key, controller.signal);
      await refresh();
      if (controller.signal.aborted) return;
      if (n === undefined) return setFailure({ message: L.unknownResult, retry: true });
      void message.success(count(L.success, n));
      onImported();
      setOpen(false);
      task.current = null;
      setDraft(undefined);
    } catch (error) {
      const result = refusal(error, draft.batch);
      if (result.retry) void refresh();
      if (!controller.signal.aborted) setFailure(result);
    } finally {
      locked.current = false;
      if (!controller.signal.aborted) setPending(false);
    }
  }

  return (
    <>
      <Button ref={trigger} icon={<Upload size={15} aria-hidden />} onClick={() => setOpen(true)}>{L.open}</Button>
      <Modal open={open} width={800} centered title={L[kind]} destroyOnHidden
        keyboard={!pending} mask={{ closable: false }} closable={!pending}
        afterOpenChange={visible => {
          if (!visible) trigger.current?.focus();
          else if (!task.current) choose.current?.focus();
        }}
        onCancel={close} cancelText={msg.common.cancel} cancelButtonProps={{ disabled: pending }}
        okText={confirmLabel} okButtonProps={{ disabled: !ready, "aria-label": confirmLabel, "aria-busy": pending }}
        onOk={() => void submit()} confirmLoading={pending}>
        <VStack gap={12} className={s.content}>
          <HStack><strong>{L.source}</strong><Tag>{env}</Tag></HStack>
          <VStack gap={4}>
            <HStack>
              <input type="file" hidden ref={input} accept=".csv,.json" aria-label={L.file} disabled={pending}
                onChange={event => {
                  const file = event.currentTarget.files?.[0];
                  event.currentTarget.value = "";
                  if (file) void select(file);
                }} />
              <Button ref={choose} onClick={() => input.current?.click()} disabled={pending}>
                {failure?.issues ? L.reselect : L.choose}
              </Button>
              <Button type="link" icon={<Download size={15} aria-hidden />} download={kind + "-params.csv"}
                href={"data:text/csv;charset=utf-8," + encodeURIComponent(sample(kind))}>{L.sample}</Button>
              {reading && <span role="status">{L.read}</span>}
              {draft && <span><bdi>{draft.name}</bdi> · <Bytes value={draft.size} /></span>}
            </HStack>
            <Sub>{L.formats}</Sub>
          </VStack>
          <VStack gap={4}>
            <span>{L.columns}</span>
            <span>{L.fields}{kind === "service" && L.mapping}</span>
            <span>{L.sensitive}{kind === "global" && L.alias}</span>
          </VStack>
          {unavailable ? <Notice type="error">{L.listUnavailable}</Notice> : !existing ? <Notice>{L.loading}</Notice>
            : existing.length >= 500 && <Notice type="warning">{L.partial}</Notice>}
          {!!issues.length && <Issues title={count(L.blocked, issues.length)} issues={issues} />}
          {draft && !issues.length && <Preview key={draft.key} batch={draft.batch} kind={kind} format={draft.format} />}
          {failure?.internal && <Notice type="error">{failure.internal}</Notice>}
          {failure && <Issues title={failure.message} issues={failure.issues} />}
        </VStack>
      </Modal>
    </>
  );
}
