// 平台升级（DESIGN.md 7.10，P3/P7）：升级遗留卡片、当前版本与候选包检测、L3 启动升级、详情确认与日志、升级历史。
import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Button, Form, Input, Modal, Skeleton, Switch } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardHead, CardScroll, Stack } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { authKeys, useMe, useNavigation, type Me, type Navigation } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { errorText, useAction } from "@/lib/query/action";
import type { Tone } from "@/lib/status";
import {
  adminApi,
  adminKeys,
  usePlatformUpgrades,
  useUpgradeDetail,
  useUpgradeLeftovers,
  type UpgradeHistoryItem,
  type UpgradeDetailResponse,
  type UpgradeListResponse,
  type UpgradeLeftoverItem,
} from "../api";
import L from "../upgradeMessages.json";
import s from "../admin.module.css";

const UP = msg.admin.upgrade;
const LF = UP.leftovers;
const C = msg.admin.common;

const upgradeTone = (st?: string): Tone => {
  switch (st) {
    case "success":
      return "success";
    case "fail":
      return "error";
    case "waiting":
      return "warning";
    case "queued":
    case "running":
      return "processing";
    default:
      return "neutral";
  }
};

type Info = UpgradeDetailResponse["info"];
type RecordData = UpgradeHistoryItem | Info;
type Action = "confirm" | "clear";
type Review = { row: UpgradeHistoryItem; action: Action };
const fields = ["recordKind", "eventType", "productVersion", "versionRecorded", "versionSource", "buildVersion", "canConfirm", "canClear"];
const isLegacy = (r: RecordData) => !fields.some(key => Object.hasOwn(r, key));
const text = (v: unknown) => typeof v === "string" ? v.trim() : "";
const validId = (v: string) => !!text(v) && v === text(v) && v !== "." && v !== ".." && !/[/\\?#\s]/.test(v);
const schema = (n?: number) => n && Number.isSafeInteger(n) && n > 0 ? "V" + n : L.unknown;
const productPattern = /^v?(0|[1-9]\d{0,4})(\.(0|[1-9]\d{0,4})){1,3}(-[A-Za-z0-9.-]{1,32})?$/;
const releasePattern = /^(0|[1-9]\d{0,2})(\.(0|[1-9]\d{0,2})){3}$/;
const sources = { installation: L.installation, release: L.release, runtime: L.runtime };

function evidence(value: unknown, recorded: unknown, source: unknown) {
  if (recorded === true && (source === "release" || source === "installation" || source === "runtime")
    && productPattern.test(text(value)) && value === text(value)) {
    return { version: value, source: sources[source] };
  }
  return { version: L.unknown, source: L.unknown };
}

function legacyList(data: UpgradeListResponse) {
  return !("currentVersion" in data || "currentVersionRecorded" in data || "currentVersionSource" in data)
    && Array.isArray(data.history) && data.history.every(isLegacy);
}

function recordVersion(row: RecordData, legacy: boolean) {
  if (legacy && isLegacy(row) && productPattern.test(text(row.version))) {
    return { version: text(row.version), source: L.old };
  }
  return evidence(row.productVersion, row.versionRecorded, row.versionSource);
}

function statusOf(row: RecordData) {
  return ("executionStatus" in row && row.executionStatus) || row.status;
}

// V1 lists carry native stage names. Both detail contracts use numeric stages.
function detailStage(info: Info) {
  switch (info.stageNum) {
    case 7: return "manualConfirm";
    case 8: return "install";
    case 15: return "end";
    default: return "";
  }
}

function eventLabel(row: RecordData, legacy: boolean) {
  if (row.recordKind === "upgrade" || (legacy && isLegacy(row))) {
    return statusOf(row) === "fail" ? L.failed : L.upgrade;
  }
  if (row.recordKind !== "installation") return L.unknown;
  switch (row.eventType) {
    case "first_install": return L.first_install;
    case "rollback": return L.rollback;
    case "upgrade": return L.upgrade;
    case "install": return L.install;
    default: return L.unknown;
  }
}

function description(row: RecordData, legacy: boolean) {
  const supplied = text(row.message) || ("description" in row && text(row.description));
  const { version } = recordVersion(row, legacy);
  const status = statusOf(row);
  if (status === "fail") return supplied || L.failed;
  if (status !== "success") return supplied || UP.statuses[status] || L.unknown;
  if (row.recordKind === "installation") {
    if (row.eventType === "first_install") return L.first;
    if (row.eventType === "rollback") return version === L.unknown ? L.rolledBack : L.backTo + " " + version;
    if (row.eventType === "install" && version === L.unknown) return L.installed;
  }
  if (version === L.unknown) return row.recordKind === "upgrade" ? L.upgraded : L.unknown;
  return supplied || (eventLabel(row, legacy) === L.upgrade ? L.to + " " + version : L.installed);
}

function stageLabel(stage: string) {
  return stage === "end" ? L.end : UP.stages[stage] ?? L.unknown;
}

// Only the four-component offline release format is comparable (internal/upgrade/release.go).
function releaseNumber(value: string) {
  if (typeof value !== "string" || !releasePattern.test(value)) return 0;
  return value.split(".").reduce((total, part) => total * 1000 + Number(part), 0);
}

function candidate(data: UpgradeListResponse) {
  const value = data.candidateVersion;
  return data.candidateAvailable === true && releaseNumber(value) > 0 ? value : "";
}

function startBlock(data: UpgradeListResponse) {
  if (!Array.isArray(data.history)) return L.recheck;
  if (data.history.some(r => ["waiting", "queued", "running"].includes(r.status))) return L.busy;
  const current = evidence(data.currentVersion, data.currentVersionRecorded, data.currentVersionSource);
  if (releaseNumber(current.version) >= releaseNumber(candidate(data))) return L.notNewer;
  return "";
}

function startable(data: UpgradeListResponse) {
  return candidate(data) && !startBlock(data) ? candidate(data) : "";
}

// Only a complete pre-E06 response may fall back to the old state machine.
function permitted(row: UpgradeHistoryItem, action: Action, legacy: boolean) {
  if (!validId(row.id) || legacy !== isLegacy(row) || schema(row.schemaVersion) === L.unknown ||
    !/^[a-f0-9]{64}$/.test(text(row.binaryDigest)) || row.binaryDigest !== text(row.binaryDigest)) return false;
  const { status, stage } = row;
  const old = legacy && releasePattern.test(text(row.version));
  const upgrade = row.recordKind === "upgrade" && row.eventType === "upgrade";
  if (action === "confirm") {
    const target = recordVersion(row, legacy).version;
    return stage === "manualConfirm" && status === "waiting" && releaseNumber(target) > 0
      && target === row.version && (old || (upgrade && row.versionSource === "release"
        && row.canConfirm === true && row.canClear === false));
  }
  const installed = row.recordKind === "installation" && eventLabel(row, legacy) !== L.unknown && status === "success";
  return stage === "end" && (status === "success" || status === "fail")
    && (old || ((upgrade || installed) && row.canClear === true && row.canConfirm === false));
}

function sameRecord(row: UpgradeHistoryItem, info: Info, legacy: boolean) {
  // In the detail only, waiting and queued are projected to running.
  const visible = row.status === "waiting" || row.status === "queued" ? "running" : row.status;
  const stage = detailStage(info);
  if (!stage || row.stage !== stage || !text(info.stage) || info.executionStatus !== row.status ||
    info.status !== visible || info.stageStatus !== visible) return false;
  // Never infer a stage from the compatibility label. Reject contradictory native labels.
  if (stage === "end" ? info.stage !== "end" :
    ["manualConfirm", "install", "end"].includes(info.stage) && info.stage !== stage) return false;
  if (legacy !== isLegacy(info) || legacy !== isLegacy(row)) return false;
  return row.id === info.id && row.recordKind === info.recordKind && row.eventType === info.eventType
    && row.canConfirm === info.canConfirm && row.canClear === info.canClear
    && row.version === info.version && row.schemaVersion === info.schemaVersion
    && row.productVersion === info.productVersion && row.versionRecorded === info.versionRecorded
    && row.versionSource === info.versionSource && row.binaryDigest === info.binarySha256
    && (legacy && !Object.hasOwn(info, "binaryDigest") || row.binaryDigest === info.binaryDigest);
}

function readError(error: unknown) {
  if (isApiError(error) && error.status === 403) return L.denied;
  if (isApiError(error) && error.status === 404) return L.missing;
  return L.read;
}

function Status({ row }: { row: RecordData }) {
  const status = statusOf(row);
  return <StatusDot tone={upgradeTone(status)}>{UP.statuses[status] ?? L.unknown}</StatusDot>;
}

function Build({ value }: { value?: string }) {
  const build = text(value);
  return build ? <span role="group" aria-label={L.build}><CopyText value={build} display={build} /></span> : L.unknown;
}

export function UpgradePage() {
  const nav = useNavigation(undefined);
  const me = useMe();
  const actor = me.data?.user;
  if (nav.isLoading || me.isLoading) return <Skeleton active />;
  if (nav.error || me.error || !actor?.id ||
    !(nav.data?.platformPermissions ?? nav.data?.permissions ?? []).includes("system.upgrade:execute")) {
    return <Notice type="error">{L.denied}</Notice>;
  }
  const write = actor.isAdmin === true;
  return <ConfirmProvider key={JSON.stringify([actor.id, write])}><UpgradeWorkspace write={write} actorId={actor.id} /></ConfirmProvider>;
}

function UpgradeWorkspace({ write, actorId }: { write: boolean; actorId: string }) {
  const client = useQueryClient();
  const confirm = useConfirm();
  const [includeResolved, setIncludeResolved] = useState(false);
  const [detailId, setDetailId] = useState<string | null>(null);
  const [resolving, setResolving] = useState<UpgradeLeftoverItem | null>(null);
  const [review, setReview] = useState<Review>();
  const [failure, setFailure] = useState("");
  const [checking, setChecking] = useState(false);
  const locked = useRef(false);
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const upgrades = usePlatformUpgrades();
  const leftovers = useUpgradeLeftovers(includeResolved);
  const detail = useUpgradeDetail(review?.row.id ?? detailId);
  const data = upgrades.error ? undefined : upgrades.data;
  const legacy = !!data && legacyList(data);
  const current = evidence(data?.currentVersion, data?.currentVersionRecorded, data?.currentVersionSource);
  const history = Array.isArray(data?.history) ? data.history : [];
  const leftoverData = leftovers.error ? undefined : leftovers.data;
  const showLeftovers = (leftoverData?.unresolvedCount ?? 0) > 0 || includeResolved;
  const selected = history.find(row => row.id === detailId);
  const info = detail.error ? undefined : detail.data?.info;
  const canWrite = write && !!data && !upgrades.isFetching;

  function stillAuthorized() {
    const me = client.getQueryState<Me>(authKeys.me);
    const nav = client.getQueryState<Navigation>(authKeys.navigation(""));
    return mounted.current && write && !me?.error && !nav?.error && me?.data?.user?.id === actorId &&
      me.data.user.isAdmin === true && (nav?.data?.platformPermissions ?? nav?.data?.permissions ?? []).includes("system.upgrade:execute");
  }

  const startUpgrade = useAction(async (version: string) => {
    const result = await adminApi.startUpgrade();
    if (!result || !validId(result.id) || result.version !== version || result.stage !== "manualConfirm" || result.status !== "waiting") {
      throw new Error(L.unconfirmed);
    }
    return result;
  }, {
    invalidate: [adminKeys.upgrades], success: UP.started, errorToast: false,
    onSuccess: result => setDetailId(result.id),
  });
  const confirmUpgrade = useAction(async (id: string) => {
    const result = await adminApi.confirmUpgrade(id);
    if (result?.id !== id || result.status !== "queued" || result.stage !== "install") throw new Error(L.unconfirmed);
  }, { invalidate: [adminKeys.upgrades], success: UP.confirmed, errorToast: false });
  const clearUpgrade = useAction(async (id: string) => {
    const result = await adminApi.clearUpgrade(id);
    if (!result || typeof result !== "object" || !("deleted" in result) || result.deleted !== true ||
      !("id" in result) || result.id !== id) throw new Error(L.unconfirmed);
  }, { success: UP.cleared, errorToast: false });
  const busy = checking || startUpgrade.isPending || confirmUpgrade.isPending || clearUpgrade.isPending;

  function start(version: string) {
    if (!canWrite || !version || busy) return;
    void confirm({
      title: UP.startTitle(version), content: UP.startBody, okText: UP.start, warning: true, typeToConfirm: version,
      onOk: async () => {
        if (locked.current) throw new Error(L.checking);
        locked.current = true;
        try {
          const latest = await upgrades.refetch();
          if (!stillAuthorized() || latest.error || !latest.data || startable(latest.data) !== version) {
            throw new Error(L.recheck);
          }
          try { await startUpgrade.mutateAsync(version); }
          catch (error) { void upgrades.refetch(); throw error; }
        } finally {
          locked.current = false;
        }
      },
    });
  }

  function allowed(row: UpgradeHistoryItem, action: Action) {
    if (!canWrite || !permitted(row, action, legacy)) return false;
    const state = client.getQueryState<UpgradeDetailResponse>(adminKeys.upgradeDetail(row.id));
    const cached = state?.data?.info;
    return !state?.error && (!state?.data || (!!cached && sameRecord(row, cached, legacy)));
  }

  function openReview(row: UpgradeHistoryItem, action: Action) {
    if (busy || !allowed(row, action)) return;
    setFailure("");
    setReview({ row, action });
  }

  const reviewed = review && history.find(row => row.id === review.row.id);
  const consistent = !!(review && reviewed && info && allowed(reviewed, review.action)
    && sameRecord(review.row, info, legacy) && sameRecord(reviewed, info, legacy));

  async function submitReview() {
    if (!review || !consistent || busy || locked.current || detail.isFetching || failure) return;
    locked.current = true;
    setChecking(true);
    const { row, action } = review;
    try {
      const [list, record] = await Promise.all([upgrades.refetch(), detail.refetch()]);
      if (!mounted.current) return;
      const matches = Array.isArray(list.data?.history) ? list.data.history.filter(item => item.id === row.id) : [];
      const latest = matches.length === 1 ? matches[0] : undefined;
      const fresh = record.data?.info;
      if (!stillAuthorized() || list.error || record.error || !list.data || !latest || !fresh || legacyList(list.data) !== legacy
        || !sameRecord(row, fresh, legacy) || !sameRecord(latest, fresh, legacy)
        || !permitted(latest, action, legacy)) {
        setFailure(L.conflict);
        return;
      }
      if (action === "confirm") await confirmUpgrade.mutateAsync(row.id);
      else {
        await clearUpgrade.mutateAsync(row.id);
        setDetailId(null);
        void upgrades.refetch();
      }
      setReview(undefined);
    } catch (error) {
      setFailure(isApiError(error) && error.status === 403 ? L.denied :
        isApiError(error) && error.status === 409 ? L.conflict : L.unconfirmed);
      void upgrades.refetch();
      void detail.refetch();
    } finally {
      locked.current = false;
      if (mounted.current) setChecking(false);
    }
  }

  const historyCols: Column<UpgradeHistoryItem>[] = [
    { key: "ver", title: L.version, width: 158, render: (_, row) =>
      <div className={s.nameCell}>
        <Mono>{recordVersion(row, legacy).version}</Mono>
        <span className={s.muted}>{eventLabel(row, legacy)}{statusOf(row) !== "success" && " · " + L.target}</span>
      </div> },
    { key: "status", title: L.state, width: 136, priority: 1, render: (_, row) =>
      <div className={s.nameCell}>
        <Status row={row} />
        <span className={s.muted}>{stageLabel(row.stage)}</span>
      </div> },
    { key: "schema", title: UP.cols.schema, width: 100, priority: 3, render: (_, row) => <Mono>{schema(row.schemaVersion)}</Mono> },
    { key: "msg", title: UP.cols.message, priority: 1, ellipsis: false, render: (_, row) =>
      <span className={s.channelLabel}>{description(row, legacy)}</span> },
    { key: "created", title: UP.cols.createdAt, width: TIME_WIDTH, priority: 1, keepWidth: true,
      render: (_, row) => <Time value={row.createdAt} /> },
    { key: "finished", title: UP.cols.finishedAt, width: TIME_WIDTH, keepWidth: true,
      render: (_, row) => <Time value={row.finishedAt} /> },
    { key: "ops", title: UP.cols.actions, width: 146, render: (_, row) => validId(row.id) && (
      <RowActions actions={[
        { key: "detail", label: C.detail, onClick: () => setDetailId(row.id) },
        allowed(row, "confirm") && { key: "confirm", label: UP.confirmInstall, onClick: () => openReview(row, "confirm") },
        allowed(row, "clear") && { key: "clear", label: UP.clear, danger: true, onClick: () => openReview(row, "clear") },
      ]} />
    ) },
  ];

  const leftoverCols: Column<UpgradeLeftoverItem>[] = [
    { key: "cat", title: LF.cols.category, width: 176, render: (_, r) => <Tag outline>{LF.categories[r.category] ?? (r.category || LF.categories.general)}</Tag> },
    { key: "src", title: LF.cols.source, width: 148, render: (_, r) => <Mono>{r.source}</Mono> },
    { key: "key", title: LF.cols.itemKey, width: 180, render: (_, r) => <Mono>{r.itemKey}</Mono> },
    { key: "reason", title: LF.cols.reason, render: (_, r) => r.reason },
    { key: "at", title: LF.cols.recordedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.recordedAt} /> },
    {
      key: "st",
      title: LF.cols.status,
      width: 100,
      render: (_, r) => (
        <StatusDot tone={r.resolvedAt ? "success" : "warning"}>{r.resolvedAt ? LF.resolved : LF.unresolved}</StatusDot>
      ),
    },
    {
      key: "ops",
      title: LF.cols.actions,
      width: 120,
      render: (_, r) =>
        canWrite && !r.resolvedAt ? (
          <RowActions actions={[{ key: "resolve", label: LF.resolve, onClick: () => setResolving(r) }]} />
        ) : null,
    },
  ];

  return (
    <CardScroll>
      <Stack>
        {showLeftovers && (
          <Card>
            <CardHead
              title={LF.title(leftoverData?.unresolvedCount ?? 0)}
              sub={LF.desc}
              extra={
                <div className={s.inlineRow}>
                  <span className={s.muted}>{LF.showResolved}</span>
                  <Switch aria-label={LF.showResolved} size="small" checked={includeResolved} onChange={setIncludeResolved} />
                </div>
              }
              line
            />
            <DataTable<UpgradeLeftoverItem>
              inset
              noFoot
              rowKey={(r) => String(r.id)}
              columns={leftoverCols}
              data={leftoverData?.items ?? []}
              query={leftovers}
              empty={{ title: LF.resolved }}
            />
          </Card>
        )}

        {leftovers.error && <Notice type="error" action={<Button onClick={() => void leftovers.refetch()}>{L.retry}</Button>}>
          {readError(leftovers.error)}
        </Notice>}
        <Card>
          <CardHead title={UP.currentTitle} line extra={
            <div className={s.inlineRow}>
              <Button loading={upgrades.isFetching} onClick={() => void upgrades.refetch()}>{UP.checkNow}</Button>
              {canWrite && data && startable(data) && (
                <Button type="primary" loading={startUpgrade.isPending} onClick={() => start(startable(data))}>{UP.start}</Button>
              )}
            </div>
          } />
          <CardBody>
            {upgrades.isLoading ? <Skeleton active paragraph={{ rows: 2 }} /> :
              !data ? <Notice type="error">{readError(upgrades.error)}</Notice> :
              <Descriptions items={[
                { label: L.current, value: <Mono>{current.version}</Mono> },
                { label: L.source, value: current.source },
                { label: L.build, value: <Build value={data.currentBuild} /> },
                { label: L.schema, value: <Mono>{schema(data.schemaVersion)}</Mono> },
                { label: UP.currentDigest, value: text(data.currentDigest)
                  ? <CopyText value={data.currentDigest} head={20} tail={10} /> : L.unknown, span: 2 },
                { label: L.candidate, span: 2, value: candidate(data) ? (
                  <div className={s.inlineRow}>
                    <Mono>{candidate(data)}</Mono>
                    {startBlock(data) && <span className={s.muted}>{startBlock(data)}</span>}
                  </div>
                ) : <span className={s.muted}>
                  {data.candidateAvailable ? L.badCandidate : text(data.candidateMessage) || L.notFound}
                </span> },
              ]} />}
          </CardBody>
        </Card>

        {data && <Card>
          <CardHead title={L.history} line />
          <DataTable<UpgradeHistoryItem> inset noFoot ariaLabel={L.history} rowKey={r => r.id}
            columns={historyCols} data={history} query={upgrades} empty={{ title: L.noHistory }} />
        </Card>}

        {detailId && !upgrades.error && (
          <FormDrawer open readOnly size={720} title={L.detail} onClose={() => setDetailId(null)} onSubmit={() => undefined}
            extraFooter={selected && info && !detail.error && !detail.isFetching && (
              <>
                {allowed(selected, "clear") &&
                  <Button danger onClick={() => openReview(selected, "clear")}>{UP.clear}</Button>}
                {allowed(selected, "confirm") &&
                  <Button type="primary" onClick={() => openReview(selected, "confirm")}>{UP.confirmInstall}</Button>}
              </>
            )}>
            {detail.isLoading ? <Skeleton active /> :
              detail.error || !info || info.id !== detailId ?
                <Notice type="error" action={<Button onClick={() => void detail.refetch()}>{L.retry}</Button>}>
                  {detail.error ? readError(detail.error) : L.badDetail}
                </Notice> :
                <RecordDetails info={info} logs={detail.data?.logs ?? []} legacy={legacy}
                  mismatch={!selected || !sameRecord(selected, info, legacy)} />}
          </FormDrawer>
        )}

        {review && (
          <Modal open destroyOnHidden title={review.action === "clear" ? L.clearTitle : UP.confirmInstallTitle(review.row.version)}
            okText={review.action === "clear" ? UP.clear : UP.confirmInstall} cancelText={C.cancel}
            okButtonProps={{ danger: review.action === "clear", disabled: !consistent || detail.isFetching || !!failure || busy }}
            confirmLoading={busy} cancelButtonProps={{ disabled: busy }} keyboard={!busy} closable={!busy} mask={{ closable: !busy }}
            onCancel={() => { if (!locked.current) setReview(undefined); }} onOk={() => void submitReview()}>
            <div className={s.formCard}>
              <div>{review.action === "clear" ? L.clearBody : UP.confirmInstallBody}</div>
              <div className={s.inlineRow}>
                <Tag>{eventLabel(review.row, legacy)}</Tag>
                <Mono>{recordVersion(review.row, legacy).version}</Mono>
                <Mono>{review.row.id}</Mono>
              </div>
              {failure || detail.error ? <Notice type="error">{failure || readError(detail.error)}</Notice>
                : detail.isFetching || upgrades.isFetching ? <Notice>{L.checking}</Notice>
                : !consistent && <Notice type="error">{L.incomplete}</Notice>}
            </div>
          </Modal>
        )}
        {resolving && write && data && !leftovers.error && (
          <ResolveLeftoverModal item={resolving} includeResolved={includeResolved} onClose={() => setResolving(null)} />
        )}
      </Stack>
    </CardScroll>
  );
}

function RecordDetails({ info, logs, legacy, mismatch }: UpgradeDetailResponse & { legacy: boolean; mismatch: boolean }) {
  const { version, source } = recordVersion(info, legacy);
  const status = statusOf(info);
  const digest = text(info.binaryDigest) || text(info.binarySha256);
  return (
    <div className={s.formCard}>
      {mismatch && <Notice type="warning">{L.incomplete}</Notice>}
      <Descriptions columns={2} items={[
        { label: L.event, value: <Tag>{eventLabel(info, legacy)}</Tag> },
        { label: UP.cols.status, value: <Status row={info} /> },
        { label: status === "success" && !legacy ? L.product : L.target, value: <Mono>{version}</Mono> },
        { label: L.source, value: source },
        { label: L.build, value: <Build value={status === "success" ? info.buildVersion : undefined} /> },
        { label: L.schema, value: <Mono>{schema(info.schemaVersion)}</Mono> },
        { label: UP.currentDigest, value: digest ? <CopyText value={digest} head={24} tail={12} /> : L.unknown, span: 2 },
        { label: L.id, value: <Mono>{info.id}</Mono> },
        { label: UP.cols.stage, value: stageLabel(detailStage(info)) },
        { label: UP.cols.createdAt, value: <Time value={info.createdAt || info.beginTime} /> },
        { label: UP.cols.finishedAt, value: <Time value={info.finishedAt || info.endTime} /> },
        { label: UP.cols.message, value: description(info, legacy), span: 2 },
      ]} />
      {status !== "success" && <Notice>{L.attempt}</Notice>}
      <div className={s.divider} />
      <h4 className={s.sectionTitle}>{UP.logsTitle}</h4>
      {logs.length === 0 ? <span className={s.muted}>{UP.noLogs}</span> :
        <div>
          {logs.map(lg => (
            <div key={lg.id} className={s.logItem}>
              <div className={s.logMeta}>
                <StatusDot tone={upgradeTone(lg.status)}>{UP.statuses[lg.status] ?? L.unknown}</StatusDot>
                <Time value={lg.createTime} />
              </div>
              <div className={s.channelLabel}>{lg.logText}</div>
            </div>
          ))}
        </div>}
    </div>
  );
}

function ResolveLeftoverModal({
  item,
  includeResolved,
  onClose,
}: {
  item: UpgradeLeftoverItem;
  includeResolved: boolean;
  onClose: () => void;
}) {
  const [note, setNote] = useState("");
  const resolve = useAction(() => adminApi.resolveLeftover(item.id, note.trim()), {
    invalidate: [adminKeys.leftovers(includeResolved), adminKeys.upgrades],
    success: LF.resolvedMsg,
    errorToast: false,
    onSuccess: onClose,
  });

  return (
    <FormModal
      open
      width={480}
      title={LF.resolveTitle}
      submitText={LF.resolve}
      submitting={resolve.isPending}
      onClose={onClose}
      onSubmit={() => resolve.mutate()}
    >
      <Form layout="vertical">
        {!!resolve.error && <Notice type="error">{errorText(resolve.error)}</Notice>}
        <Form.Item label={LF.noteLabel}>
          <Input.TextArea rows={3} value={note} onChange={(e) => setNote(e.target.value)} placeholder={LF.notePlaceholder} maxLength={500} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
