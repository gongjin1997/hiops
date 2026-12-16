import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { Bytes, CopyText, Mono, Time } from "@/components/Display/Display";
import { RowAction } from "@/components/IconButton/IconButton";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { internalError } from "@/components/Notice/RequestError";
import { Notice } from "@/components/Notice/Notice";
import { StatusDot } from "@/components/Status/Status";
import { msg } from "@/i18n";
import { authKeys, useMe, useNavigation, type Me, type Navigation } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { opsKeys, type KernelRun, type KernelRunTarget } from "./api";
import { legacyCollectionLimit, collectionRows, type FileReceipt } from "./collection";
import { capability, VerificationError, verifyCollection } from "./collectionDownload";
import T from "./i18n/zh-CN/collect.json";
import { execStatusTone } from "./util";
import s from "./ops.module.css";

type Row = ReturnType<typeof collectionRows>[number];

function mayCollect(env: string, nav?: Navigation) {
  return (nav?.environmentId === undefined || nav.environmentId === env)
    && nav?.permissions?.includes("ops.record:read") && nav.permissions.includes("ops.collect:execute");
}

function TargetStatus({ target, file }: Row) {
  if (file) return <StatusDot tone="success">{T.verified}</StatusDot>;
  const status = target.status;
  if (status === "succeeded" || status === "succeeded_with_warnings") return <StatusDot tone="warning">{T.incomplete}</StatusDot>;
  return <StatusDot tone={execStatusTone(status)}>{msg.ops.execStatus[status] ?? T.hold}</StatusDot>;
}

function ReceiptInfo({ target, file }: Row) {
  if (!file) {
    if (target.status === "succeeded") return T.invalidReceipt;
    const error = target.errorMessage;
    return error && /[\\/]/.test(error) ? T.failed : error || msg.common.empty;
  }
  const range = file.range;
  return <VStack gap={2}>
    {range && <>
      <span className={s.strong}>{range.mode === "tail"
        ? T.tailSummary.replace("{bytes}", String(range.tailBytes)) : T.full}</span>
      <HStack gap={4} className={s.muted}>
        <span>{T.source.replace("{source}", String(range.sourceSize))}</span>
        <span>{T.offset.replace("{offset}", String(range.offset))}</span>
      </HStack>
      {range.mode === "tail" && range.sourceSize < range.tailBytes && <span className={s.muted}>{T.short}</span>}
    </>}
    <HStack>
      {range ? <span>{T.actual.replace("{bytes}", String(file.size))}</span> :
        <span title={file.size + " B"}><Bytes value={file.size} /></span>}
      <CopyText value={file.sha256} head={7} />
    </HStack>
    <span className={s.muted}><Time value={file.expiresAt} /></span>
    {file.nodeUser && <span className={s.muted}>{T.nodeUser.replace("{user}", file.nodeUser)}</span>}
  </VStack>;
}

export function CollectionResults({ env, run, rows, controls }: {
  env: string; run: KernelRun; rows: Row[]; controls: (target: KernelRunTarget) => ReactNode;
}) {
  const me = useMe();
  const user = me.data?.user;
  const nav = useNavigation(env);
  const [denied, setDenied] = useState(false);
  const [largeTarget, setLargeTarget] = useState("");
  const authorized = run.envId === env && !denied && !me.error && !!user?.id && user.subjectType === "user" && run.actorType === "user" &&
    !nav.error && mayCollect(env, nav.data);
  const waiting = run.status === "pending" || run.status === "running";
  const count = rows.filter(row => row.file).length;

  if (!rows.length) return <Notice type={waiting ? "info" : "warning"}>{waiting ? T.waiting : T.missing}</Notice>;
  const columns: Column<Row>[] = [
    { key: "host", title: msg.ops.runs.detailPage.targetCols.target, render: (_, { target }) =>
      <span title={target.targetKey}><Mono>{target.targetKey}</Mono></span> },
    { key: "status", title: msg.ops.runs.detailPage.targetCols.status, priority: 1, width: 124, keepWidth: true, ellipsis: false,
      render: (_, row) => <TargetStatus {...row} /> },
    {
      key: "digest", title: T.fileInfo, priority: 1, width: 260, ellipsis: false,
      render: (_, row) => <ReceiptInfo {...row} />,
    },
    { key: "ops", title: msg.ops.runs.cols.actions, width: 112, render: (_, { target, file }) => {
      if (!file) return controls(target);
      if (!authorized) return T.denied;
      if (user.id !== run.actor) return T.ownerOnly;
      return <Download key={JSON.stringify([env, run.id, target.id, target.targetKey, file])} env={env} run={run.id} target={target}
        file={file} onDenied={() => setDenied(true)} onLarge={setLargeTarget}
        blocked={!!largeTarget && largeTarget !== target.id && file.size > legacyCollectionLimit} />;
    } },
  ];

  return <VStack gap={12}>
    {waiting && <Notice>{T.waiting}</Notice>}
    {authorized && user.id === run.actor && rows.some(row => row.file && row.file.size > legacyCollectionLimit) &&
      <Notice>{T.large}</Notice>}
    <SectionTitle extra={T.total.replace("{count}", String(count)).replace("{total}", String(rows.length))}>{T.receipt}</SectionTitle>
    <DataTable columns={columns} data={rows} rowKey={row => row.target.id} query={LOADED}
      ariaLabel={T.receipt} empty={{ title: T.missing }} />
  </VStack>;
}

function Download({ env, run, target, file, onDenied, onLarge, blocked }: {
  env: string; run: string; target: KernelRunTarget; file: FileReceipt; onDenied: () => void;
  onLarge: (id: string) => void; blocked: boolean;
}) {
  const client = useQueryClient();
  const until = Date.parse(file.expiresAt);
  const [terminal, setTerminal] = useState("");
  const [failed, setFailed] = useState<ReactNode>();
  const [busy, setBusy] = useState(false);
  const [percent, setPercent] = useState<number>();
  const [notice, setNotice] = useState("");
  const active = useRef<AbortController | null>(null);
  const large = file.size > legacyCollectionLimit;
  useLayoutEffect(() => () => {
    if (active.current) {
      active.current.abort();
      active.current = null;
      if (large) onLarge("");
    }
  }, [large, onLarge]);
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout>;
    const expire = () => {
      const ms = until - Date.now();
      if (ms > 0) timer = setTimeout(expire, Math.min(ms, 2147483647));
      else {
        active.current?.abort();
        setTerminal(T.expired);
      }
    };
    expire();
    return () => clearTimeout(timer);
  }, [until]);

  if (terminal || Date.now() >= until) return <span role="status">{terminal || T.expired}</span>;
  const unsupported = capability(file.size);
  if (unsupported) return <span>{unsupported}</span>;

  // A response can resolve before React commits a permission or receipt update.
  // Check the current cache snapshot as well as aborting on unmount.
  function stillCurrent() {
    const me = client.getQueryState<Me>(authKeys.me);
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    const execution = client.getQueryState<KernelRun>(opsKeys.execution(env, run));
    const current = execution?.data;
    const user = me?.data?.user;
    if (!user?.id || user.subjectType !== "user" || current?.actorType !== "user" || current.actor !== user.id ||
      me?.error || nav?.error || execution?.error || !mayCollect(env, nav?.data)) return false;
    const row = collectionRows(env, run, current).find(r => r.target.id === target.id);
    return row?.target.targetKey === target.targetKey && row.file?.size === file.size &&
      row.file.sha256 === file.sha256 && row.file.expiresAt === file.expiresAt &&
      JSON.stringify(row.file.range) === JSON.stringify(file.range);
  }

  async function save() {
    if (blocked || active.current || Date.now() >= until) return;
    if (!stillCurrent()) return setTerminal(T.unavailableFile);
    const op = new AbortController();
    active.current = op;
    if (large) onLarge(target.id);
    setBusy(true);
    setFailed(undefined);
    setNotice("");
    setPercent(undefined);
    try {
      const blob = await verifyCollection(env, run, target.id, file, op.signal, setPercent);
      if (op.signal.aborted || active.current !== op || Date.now() >= until) return;
      if (!stillCurrent()) return setTerminal(T.unavailableFile);
      const a = document.createElement("a");
      a.download = "collection.bin";
      a.href = URL.createObjectURL(blob);
      try {
        a.click();
        setNotice(T.ready);
      } finally {
        setTimeout(() => URL.revokeObjectURL(a.href), 0);
      }
    } catch (error) {
      if (op.signal.aborted) return;
      const status = isApiError(error) ? error.status : 0;
      if (status === 401 || status === 403) onDenied();
      else if (status === 410) setTerminal(T.expired);
      else if (status === 404) setTerminal(T.unavailableFile);
      else if (error instanceof VerificationError) setTerminal(error.message);
      else {
        const failure = internalError(error);
        setFailed(failure?.content ?? failure?.text ?? T.tryAgain);
      }
    } finally {
      if (active.current === op) {
        active.current = null;
        if (large) onLarge("");
        setBusy(false);
      }
    }
  }

  return <VStack gap={2}>
    {busy ? <>
      <span role="status">{percent === undefined ? T.downloading : T.checking + " " + percent + "%"}</span>
      <RowAction aria-label={T.cancel + " " + target.targetKey} onClick={() => {
        active.current?.abort();
        setNotice(T.cancelled);
      }}>{T.cancel}</RowAction>
    </> : <RowAction aria-label={T.download + " " + target.targetKey} disabled={blocked} disabledReason={T.oneAtTime}
      onClick={() => void save()}>{T.download}</RowAction>}
    {notice && <span className={s.muted} role="status">{notice}</span>}
    {failed && <span className={s.accountError} role="alert">{failed}</span>}
  </VStack>;
}
