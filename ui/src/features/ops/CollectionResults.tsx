import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { Bytes, CopyText, Mono, Time } from "@/components/Display/Display";
import { RowAction } from "@/components/IconButton/IconButton";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { StatusDot } from "@/components/Status/Status";
import { msg } from "@/i18n";
import { useMe, usePermissions } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { getCollectedFile, type KernelRun, type KernelRunTarget } from "./api";
import type { collectionRows, FileReceipt } from "./collection";
import T from "./i18n/zh-CN/collect.json";
import { execStatusTone } from "./util";
import s from "./ops.module.css";

type Row = ReturnType<typeof collectionRows>[number];

function TargetStatus({ target, file }: Row) {
  if (file) return <StatusDot tone="success">{T.verified}</StatusDot>;
  const status = target.status;
  if (status === "succeeded" || status === "succeeded_with_warnings") return <StatusDot tone="warning">{T.incomplete}</StatusDot>;
  return <StatusDot tone={execStatusTone(status)}>{msg.ops.execStatus[status] ?? T.hold}</StatusDot>;
}

export function CollectionResults({ env, run, rows, controls }: {
  env: string; run: KernelRun; rows: Row[]; controls: (target: KernelRunTarget) => ReactNode;
}) {
  const me = useMe();
  const user = me.data?.user;
  const perms = usePermissions(env);
  const [denied, setDenied] = useState(false);
  const authorized = !denied && !me.error && !!user?.id && user.subjectType === "user" && run.actorType === "user" &&
    !perms.error && perms.all("ops.record:read", "ops.collect:execute");
  const waiting = run.status === "pending" || run.status === "running";
  const count = rows.filter(row => row.file).length;

  if (!rows.length) return <Notice type={waiting ? "info" : "warning"}>{waiting ? T.waiting : T.missing}</Notice>;
  const columns: Column<Row>[] = [
    { key: "host", title: msg.ops.runs.detailPage.targetCols.target, render: (_, { target }) =>
      <span title={target.targetKey}><Mono>{target.targetKey}</Mono></span> },
    { key: "status", title: msg.ops.runs.detailPage.targetCols.status, priority: 1, width: 130,
      render: (_, row) => <TargetStatus {...row} /> },
    {
      key: "digest", title: T.fileInfo, priority: 1, width: 254, ellipsis: false,
      render: (_, { target, file }) => file ? <VStack gap={2}>
        <HStack><Bytes value={file.size} /><CopyText value={file.sha256} head={7} /></HStack>
        <span className={s.muted}><Time value={file.expiresAt} /></span>
      </VStack> : target.errorMessage || msg.common.empty,
    },
    { key: "ops", title: msg.ops.runs.cols.actions, width: 136, render: (_, { target, file }) => {
      if (!file) return controls(target);
      if (!authorized) return T.denied;
      if (user.id !== run.actor) return T.ownerOnly;
      return <Download key={JSON.stringify([env, run.id, target.id, file])} env={env} run={run.id} target={target}
        file={file} onDenied={() => setDenied(true)} />;
    } },
  ];

  return <VStack gap={12}>
    {waiting && <Notice>{T.waiting}</Notice>}
    <SectionTitle extra={T.total.replace("{count}", String(count)).replace("{total}", String(rows.length))}>{T.receipt}</SectionTitle>
    <DataTable columns={columns} data={rows} rowKey={row => row.target.id} query={LOADED}
      ariaLabel={T.receipt} empty={{ title: T.missing }} />
  </VStack>;
}

function Download({ env, run, target, file, onDenied }: {
  env: string; run: string; target: KernelRunTarget; file: FileReceipt; onDenied: () => void;
}) {
  const until = Date.parse(file.expiresAt);
  const [terminal, setTerminal] = useState("");
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  const active = useRef<AbortController | null>(null);
  useLayoutEffect(() => () => active.current?.abort(), []);
  useEffect(() => {
    const timer = setTimeout(() => {
      active.current?.abort();
      setTerminal(T.expired);
    }, Math.max(0, until - Date.now()));
    return () => clearTimeout(timer);
  }, [until]);

  if (terminal || Date.now() >= until) return <span role="status">{terminal || T.expired}</span>;
  if (!globalThis.crypto?.subtle) return <span>{T.insecure}</span>;

  async function save() {
    if (active.current || Date.now() >= until) return;
    const op = new AbortController();
    active.current = op;
    setBusy(true);
    setFailed(false);
    try {
      const blob = await getCollectedFile(env, run, target.id, op.signal);
      op.signal.throwIfAborted();
      if (blob?.type !== "application/octet-stream" || blob.size !== file.size) {
        setTerminal(T.badFile);
        return;
      }
      const digest = await crypto.subtle.digest("SHA-256", await blob.arrayBuffer());
      op.signal.throwIfAborted();
      const hex = Array.from(new Uint8Array(digest), n => n.toString(16).padStart(2, "0")).join("");
      if (hex !== file.sha256) {
        setTerminal(T.badFile);
        return;
      }
      if (Date.now() >= until) return;
      const a = document.createElement("a");
      a.download = "collection.bin";
      a.href = URL.createObjectURL(blob);
      try { a.click(); } finally { setTimeout(() => URL.revokeObjectURL(a.href), 0); }
    } catch (error) {
      if (op.signal.aborted) return;
      const status = isApiError(error) ? error.status : 0;
      if (status === 401 || status === 403) onDenied();
      else if (status === 410) setTerminal(T.expired);
      else if (status === 404) setTerminal(T.unavailableFile);
      else setFailed(true);
    } finally {
      active.current = null;
      setBusy(false);
    }
  }

  return <VStack gap={2}>
    <RowAction aria-label={`${T.download} ${target.targetKey}`} disabled={busy} onClick={() => void save()}>
      {busy ? T.downloading : T.download}
    </RowAction>
    {failed && <span className={s.accountError} role="alert">{T.tryAgain}</span>}
  </VStack>;
}
