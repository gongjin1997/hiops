// 分批变更详情（DESIGN.md 7.12，P3）：查看每个批次关联发布状态、操作历史时间线，执行放行下一批、重试失败批次、放弃剩余批次、验收与取消。
import { useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Button, Input, Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { ObjectPanel, Timeline } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { FormModal } from "@/components/Overlay/Forms";
import { EmptyState, ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  executeChangeAction,
  executeChangeNamedAction,
  releaseKeys,
  useChange,
  type ChangeBatch,
} from "../api";
import { changeStateTone, releaseStatusTone } from "../util";
import s from "../release.module.css";

const C = msg.release.changes;
const D = C.detailPage;
const ST = msg.release.changeState;
const RST = msg.release.status;
const READY_QUERY = { isLoading: false, isFetching: false, error: null, refetch: () => undefined };

type ActionKind = "release" | "retry-batch" | "abandon-remaining" | "accept" | "cancel";

export function ChangeDetailPage() {
  const env = useRequiredEnvId();
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const perms = usePermissions(env);

  const canExec = perms.has("release.change:execute");
  const canAccept = perms.has("release.change:accept") || canExec;

  const query = useChange(env, id);
  const [modal, setModal] = useState<{ kind: ActionKind; label: string } | null>(null);
  const [reason, setReason] = useState("");

  const act = useAction(
    ({ kind, text, revision }: { kind: ActionKind; text: string; revision: number }) =>
      kind === "retry-batch" || kind === "abandon-remaining"
        ? executeChangeNamedAction(env, id ?? "", kind, { revision, reason: text })
        : executeChangeAction(env, id ?? "", { action: kind, revision, reason: text }),
    {
      invalidate: [releaseKeys.change(env, id ?? ""), releaseKeys.changes(env)],
      success: D.actionDone,
      onSuccess: () => {
        setModal(null);
        setReason("");
      },
    },
  );

  if (query.isLoading) {
    return (
      <SplitCard>
        <Pane width="side"><div className={s.pad}><Skeleton active /></div></Pane>
        <Pane><div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div></Pane>
      </SplitCard>
    );
  }
  if (query.error || !query.data) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }

  const { plan, batches, history } = query.data;
  const totalBatches = (plan.spec?.batches ?? []).length;

  const batchCols: Column<ChangeBatch>[] = [
    { key: "idx", title: D.batchCols.index, width: 96, render: (_, r) => C.batchLabel(r.index) },
    { key: "rel", title: D.batchCols.release, render: (_, r) => <Mono>{r.releaseId}</Mono> },
    {
      key: "st",
      title: D.batchCols.state,
      width: 112,
      render: (_, r) => <StatusDot tone={releaseStatusTone(r.state)}>{RST[r.state] ?? r.state}</StatusDot>,
    },
    {
      key: "ops",
      title: D.batchCols.actions,
      width: 120,
      render: (_, r) => (
        <RowActions actions={[{ key: "go", label: D.openRelease, onClick: () => navigate(envHref(env, `release/releases/${enc(r.releaseId)}`)) }]} />
      ),
    },
  ];

  const canReleaseNext = canExec && (plan.state === "approved" || plan.state === "paused") && plan.nextBatch < totalBatches;
  const canRetryBatch = canExec && (plan.state === "failed" || plan.state === "paused");
  const canAbandonRem = canExec && (plan.state === "paused" || plan.state === "failed") && plan.nextBatch < totalBatches;
  const canAcceptNow = canAccept && plan.state === "review";
  const canCancelNow = canExec && !["accepted", "rejected", "cancelled"].includes(plan.state);

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={plan.spec?.name || plan.id}
          meta={<StatusDot tone={changeStateTone(plan.state)}>{ST[plan.state] ?? plan.state}</StatusDot>}
          facts={[
            { label: D.facts.app, value: plan.spec?.application ? <Mono>{plan.spec.application}</Mono> : msg.common.empty },
            { label: D.facts.targetEnv, value: plan.spec?.environment ? <Tag>{plan.spec.environment}</Tag> : msg.common.empty },
            { label: D.facts.requester, value: <Person name={plan.requesterName || plan.requester} /> },
            { label: D.facts.revision, value: `r${plan.revision}` },
            { label: D.facts.createdAt, value: <Time value={plan.createdAt} /> },
          ]}
        />
      </Pane>

      <Pane>
        <CardHead
          title={plan.spec?.name || plan.id}
          line
          extra={
            <HStack>
              {canReleaseNext && (
                <Button type="primary" onClick={() => setModal({ kind: "release", label: D.actions.release })}>
                  {D.actions.release}
                </Button>
              )}
              {canRetryBatch && (
                <Button onClick={() => setModal({ kind: "retry-batch", label: D.actions.retryBatch })}>
                  {D.actions.retryBatch}
                </Button>
              )}
              {canAbandonRem && (
                <Button onClick={() => setModal({ kind: "abandon-remaining", label: D.actions.abandonRemaining })}>
                  {D.actions.abandonRemaining}
                </Button>
              )}
              {canAcceptNow && (
                <Button type="primary" onClick={() => setModal({ kind: "accept", label: D.actions.accept })}>
                  {D.actions.accept}
                </Button>
              )}
              {canCancelNow && (
                <Button danger onClick={() => setModal({ kind: "cancel", label: D.actions.cancel })}>
                  {D.actions.cancel}
                </Button>
              )}
            </HStack>
          }
        />

        <CardBody scroll>
          <VStack gap={20}>
            <SectionTitle>{D.batchesTitle}</SectionTitle>
            <DataTable<ChangeBatch> columns={batchCols} data={batches} rowKey={(r) => `${r.index}:${r.releaseId}`} query={READY_QUERY} empty={{ title: D.noBatches }} />

            <SectionTitle>{D.historyTitle}</SectionTitle>
            {history.length === 0 ? (
              <EmptyState title={D.noHistory} />
            ) : (
              <Timeline
                items={history.map((h) => ({
                  key: `${h.revision}:${h.action}`,
                  what: `${h.action} · ${h.actor}${h.reason ? ` — ${h.reason}` : ""}`,
                  when: <Time value={h.at} />,
                  tone: h.action === "accept" ? "success" : h.action === "cancel" || h.action === "reject" ? "error" : "neutral",
                }))}
              />
            )}
          </VStack>
        </CardBody>
      </Pane>

      <FormModal
        open={modal !== null}
        title={modal ? D.reasonTitle(modal.label) : ""}
        submitText={modal?.label ?? msg.common.ok}
        submitting={act.isPending}
        onClose={() => {
          setModal(null);
          setReason("");
        }}
        onSubmit={() => {
          if (!modal || reason.trim().length < 2) return;
          void act.mutateAsync({ kind: modal.kind, text: reason.trim(), revision: plan.revision });
        }}
      >
        <VStack gap={8}>
          <Input.TextArea rows={3} value={reason} onChange={(e) => setReason(e.target.value)} placeholder={D.reasonLabel} />
        </VStack>
      </FormModal>
    </SplitCard>
  );
}
