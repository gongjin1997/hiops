import { useEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router";
import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query";
import { Button, Segmented, Skeleton } from "antd";
import { msg } from "@/i18n";
import { DataTable, RowActions, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { HexGrid, HexLegend, hexSizeFor, type HexGroup } from "@/components/Hex/HexGrid";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { ReasonModal } from "@/components/Overlay/Forms";
import { EmptyState, ErrorState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { errorText } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import { deliveryKeys, runSitePrecheck, useLatestPrecheck, waivePrecheckItem, type PrecheckItem } from "../api";
import { commandError, rejectedCommand } from "../projectActions";
import { isPrecheckWaivable, precheckStatusTone } from "../util";
import s from "../delivery.module.css";

const D = msg.delivery;

function countHexStates(groups: HexGroup[]): Record<string, number> {
  const counts: Record<string, number> = {};
  for (const g of groups) {
    for (const it of g.items) counts[it.state] = (counts[it.state] ?? 0) + 1;
  }
  return counts;
}

interface VersionPrecheckProps {
  env: string;
  projectId: string;
  versionId: string;
  label: string;
  blocked: boolean;
  canExec: boolean;
}

type Operation = { action: "run" } | { action: "waive"; runId: string; itemId: string; reason: string };

export function VersionPrecheck({ env, projectId, versionId, label, blocked, canExec }: VersionPrecheckProps) {
  const client = useQueryClient();
  const precheck = useLatestPrecheck(env, projectId, versionId);
  const run = precheck.data;
  const [params] = useSearchParams();
  const inspect = params.has("precheckId") && params.get("versionId") === versionId;
  const exact = inspect && !precheck.isFetching && !precheck.error && !!run && params.getAll("precheckId").length === 1 &&
    params.getAll("versionId").length === 1 && run.id === params.get("precheckId");
  const marker = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (exact) {
      marker.current?.focus({ preventScroll: true });
      marker.current?.scrollIntoView?.({ block: "center" });
    }
  }, [exact, run?.id]);
  const [view, setView] = useState<"table" | "hex">("table");
  const [hidden, setHidden] = useState<string[]>([]);
  const [requested, setRequested] = useState<PrecheckItem | null>(null);
  const key = deliveryKeys.precheck(env, projectId, versionId);
  const pending = useIsMutating({ mutationKey: key }) > 0;
  useEffect(() => {
    if (rejectedCommand(precheck.error)) void client.invalidateQueries({ queryKey: deliveryKeys.project(env, projectId) });
  }, [client, env, projectId, precheck.error]);
  const operation = useMutation({
    mutationKey: key,
    mutationFn: (op: Operation) => op.action === "run"
      ? runSitePrecheck(env, versionId)
      : waivePrecheckItem(env, op.runId, op.itemId, op.reason),
    onSuccess: () => setRequested(null),
    onSettled: async (_, error) => {
      if (error && !rejectedCommand(error)) return;
      await Promise.all([
        client.invalidateQueries({ queryKey: key }),
        client.invalidateQueries({ queryKey: deliveryKeys.project(env, projectId) }),
      ]);
    },
  });
  const busy = precheck.isFetching || operation.isPending || pending;
  const expired = isApiError(precheck.error) && ["precheck_expired", "precheck_stale"].includes(precheck.error.code);
  const error = operation.isError ? errorText(rejectedCommand(operation.error) ? commandError(operation.error) : operation.error) : "";
  const submit = (op: Operation) => {
    if (!canExec || busy || client.isMutating({ mutationKey: key })) return;
    operation.mutate(op);
  };
  const items = useMemo(() => run?.items ?? [], [run]);
  const waivable = (item: PrecheckItem) => canExec && !!run && item.runId === run.id && !!item.id &&
    !precheck.error && item.status === "failed" && isPrecheckWaivable(item);
  // 原记录被其他人重查或豁免时，旧弹窗不能沿用到新记录。
  const waiveItem = requested && items.find((it) => it.id === requested.id && it.runId === requested.runId && waivable(it));
  const hexGroups = useMemo<HexGroup[]>(() => {
    const map = new Map<string, HexGroup>();
    for (const it of items) {
      const cat = D.precheck.category[it.category] ?? it.category;
      const g = map.get(cat) ?? { key: it.category, name: cat, items: [] };
      const st = it.status === "passed" || it.status === "waived" ? "ok" : it.status === "warning" ? "warn" : it.status === "failed" ? "err" : "idle";
      g.items.push({ id: it.id, state: st, name: it.targetHost || it.serviceName || it.checkName, why: it.message });
      map.set(cat, g);
    }
    return [...map.values()];
  }, [items]);

  const checkLabels = { ok: D.precheck.status.passed, warn: D.precheck.status.warning, err: D.precheck.status.failed, idle: D.precheck.status.pending };

  return (
    <VStack gap={12} role="region" aria-label={label} aria-busy={busy}>
      {inspect && !precheck.isFetching && (exact
        ? <div ref={marker} tabIndex={-1}><Notice type="info">{D.precheck.lastRun} · {versionId} · {run.id}</Notice></div>
        : <Notice type="warning">{D.precheck.wrongRun}</Notice>)}
      <SectionTitle
        extra={
          <HStack justify="end">
            {run && !precheck.error && (
              <Segmented
                size="small"
                value={view}
                onChange={(v) => setView(v as "table" | "hex")}
                options={[
                  { value: "table", label: D.precheck.viewTable },
                  { value: "hex", label: D.precheck.viewHex },
                ]}
              />
            )}
            {canExec && !precheck.isPending && (!precheck.error || expired) && (
              <Button size="small" loading={pending} disabled={busy} onClick={() => submit({ action: "run" })}>
                {run || expired ? D.precheck.rerun : D.precheck.run}
              </Button>
            )}
          </HStack>
        }
      >
        {label}
      </SectionTitle>
      {error && !waiveItem && <Notice type="error">{error}</Notice>}
      {run && !precheck.error && (
        <HStack>
          {blocked && run.gateSatisfied && <StatusDot tone="warning">{D.precheck.historyOnly}</StatusDot>}
          <span className={s.muted}>{D.precheck.lastRun} <Time value={run.createdAt} /></span>
          <span>{D.precheck.summary(run.passedCount, run.warningCount, run.failedCount, run.waivedCount)}</span>
        </HStack>
      )}
      {precheck.isPending ? (
        <Skeleton active paragraph={{ rows: 2 }} />
      ) : precheck.error ? (
        <ErrorState error={rejectedCommand(precheck.error) ? commandError(precheck.error) : precheck.error} onRetry={busy || expired ? undefined : () => void precheck.refetch()} />
      ) : !run ? (
        <EmptyState title={D.precheck.noRun} description={canExec ? D.precheck.noRunDesc : undefined} />
      ) : view === "hex" ? (
        <VStack gap={12}>
          <HexLegend
            mode="check"
            counts={countHexStates(hexGroups)}
            hidden={hidden}
            labels={checkLabels}
            onToggle={(st) => setHidden((prev) => (prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st]))}
          />
          <HexGrid mode="check" groups={hexGroups} hidden={hidden} labels={checkLabels} ariaLabel={label} size={hexSizeFor(items.length)} />
        </VStack>
      ) : (
        <DataTable<PrecheckItem>
          columns={[
            { key: "host", title: D.precheck.cols.host, width: 150, render: (_, r) => (r.targetHost ? <Mono>{r.targetHost}</Mono> : msg.common.empty) },
            { key: "svc", title: D.precheck.cols.service, width: 140, render: (_, r) => r.serviceName || msg.common.empty },
            { key: "cat", title: D.precheck.cols.category, width: 130, priority: 1, render: (_, r) => D.precheck.category[r.category] ?? r.category },
            {
              key: "st",
              title: D.precheck.cols.status, priority: 1,
              width: 108,
              render: (_, r) => <StatusDot tone={precheckStatusTone(r.status)}>{D.precheck.status[r.status] ?? r.status}</StatusDot>,
            },
            { key: "msg", title: D.precheck.cols.message, dataIndex: "message", priority: 1, ellipsis: false },
            { key: "at", title: D.precheck.cols.checkedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.checkedAt} /> },
            {
              key: "ops",
              title: D.precheck.cols.actions,
              width: 100,
              render: (_, r) =>
                r.status === "failed" && !isPrecheckWaivable(r) ? (
                  <span className={s.muted}>{D.precheck.nonWaivable}</span>
                ) : (
                  <RowActions
                    actions={[
                      waivable(r)
                        ? { key: "waive", label: D.precheck.waive, disabled: busy, disabledReason: msg.common.loading, onClick: () => { operation.reset(); setRequested(r); } }
                        : false,
                    ]}
                  />
                ),
            },
          ]}
          data={items}
          rowKey={(r) => r.id}
          query={precheck} ariaLabel={label} inset noFoot
          empty={{ title: D.precheck.noItems }}
        />
      )}

      <ReasonModal
        open={!!waiveItem}
        title={waiveItem ? D.precheck.waiveTitle(waiveItem.checkName) : ""}
        placeholder={D.detail.reason}
        submitText={D.precheck.waive}
        submitting={busy}
        onClose={() => { if (!busy) setRequested(null); }}
        onSubmit={(reason) => {
          if (waiveItem) submit({ action: "waive", runId: waiveItem.runId, itemId: waiveItem.id, reason });
        }}
      >
        <p>{label}</p>
        <p>{D.precheck.waiveBody}</p>
        {error && <Notice type="error">{error}</Notice>}
      </ReasonModal>
    </VStack>
  );
}
