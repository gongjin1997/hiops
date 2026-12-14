// 执行记录详情（DESIGN.md 7.10，P7）：展示统一执行内核的步骤与目标主机状态，支持终止、重试与待核对目标的人工确认/放弃。
import { useState } from "react";
import { useLocation, useParams, useSearchParams } from "react-router";
import { Button, Skeleton } from "antd";
import { msg } from "@/i18n";
import { NotFound, RequirePerm } from "@/components/Guard/Guard";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, LOADED, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { ObjectPanel } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { ReasonModal } from "@/components/Overlay/Forms";
import { ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { executeKernelAction, opsKeys, useExecutionRun, type KernelRunTarget } from "../api";
import { isRecordType, validRunId } from "@/lib/executions/links";
import { CheckDetail, RecordDetail } from "./RecordDetail";
import { execStatusTone } from "../util";
import { collectionRows, isCollection } from "../collection";
import { CollectionResults } from "../CollectionResults";
import T from "../i18n/zh-CN/collect.json";
import s from "../ops.module.css";

const D = msg.ops.runs.detailPage;
const ST = msg.ops.execStatus;

type KernelAction = "cancel" | "retry" | "reconcile" | "confirm-succeeded" | "abandon";

export function RunDetailPage() {
  const env = useRequiredEnvId();
  const { id } = useParams<{ id: string }>();
  const [params] = useSearchParams();
  const sources = params.getAll("source");
  if (!id || !validRunId(id) || sources.length > 1) return <NotFound />;
  if (!sources.length) return <KernelDetail key={id} env={env} id={id} />;
  const source = sources[0];
  if (source === "check") {
    return <RequirePerm any={["observe.metric:read"]}><CheckDetail env={env} id={id} /></RequirePerm>;
  }
  if (!isRecordType(source)) return <NotFound />;
  return <RecordDetail env={env} id={id} type={source} />;
}

function KernelDetail({ env, id }: { env: string; id: string }) {
  const perms = usePermissions(env);
  const location = useLocation();

  const query = useExecutionRun(env, id);
  const run = query.data;

  const [modal, setModal] = useState<{ action: KernelAction; label: string; targetId?: string; stepId?: string } | null>(null);

  const act = useAction(
    ({ action, targetId, stepId, text }: { action: KernelAction; targetId?: string; stepId?: string; text?: string }) =>
      executeKernelAction(env, id, action, { targetId, stepId, rationale: text }),
    {
      invalidate: [opsKeys.execution(env, id)],
      success: D.actionDone,
      onSuccess: () => setModal(null),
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
  if (query.error || !run) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  }

  const collecting = location.state?.collection === id || isCollection(run);
  const rows = collecting ? collectionRows(env, id, run) : [];
  const canControl = collecting ? rows.length > 0 && perms.has("deploy.stack:execute")
    : perms.has("deploy.stack:execute") || perms.has("ops.command:execute");
  const running = run.status === "running" || run.status === "pending";
  const missing = collecting && ["succeeded", "succeeded_with_warnings"].includes(run.status) &&
    (!rows.length || rows.some(row => !row.file));
  const needsHuman = run.status === "unconfirmed" || run.status === "manual_intervention";

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={run.name}
          meta={missing ? <StatusDot tone="warning">{T.incomplete}</StatusDot>
            : <StatusDot tone={execStatusTone(run.status)}>{ST[run.status] ?? run.status}</StatusDot>}
          facts={[
            { label: D.facts.kind, value: <Tag>{run.kind}</Tag> },
            { label: D.facts.actor, value: <Person name={run.actor} /> },
            { label: D.facts.createdAt, value: <Time value={run.createdAt} /> },
            { label: D.facts.finishedAt, value: <Time value={run.finishedAt} /> },
          ]}
        />
      </Pane>

      <Pane>
        <CardHead
          title={run.name}
          line
          extra={
            canControl ? (
              <HStack>
                {running && (
                  <Button danger loading={act.isPending} onClick={() => setModal({ action: "cancel", label: D.actions.cancel })}>
                    {D.actions.cancel}
                  </Button>
                )}
                {!collecting && (run.status === "failed" || run.status === "cancelled" || needsHuman) && (
                  <Button type="primary" loading={act.isPending} onClick={() => void act.mutateAsync({ action: "retry" })}>
                    {D.actions.retry}
                  </Button>
                )}
              </HStack>
            ) : undefined
          }
        />

        <CardBody scroll>
          <VStack gap={20}>
            {!collecting && needsHuman && <Notice type="warning">{D.unconfirmedHint}</Notice>}
            {run.errorMessage && <Notice type="error">{run.errorMessage}</Notice>}

            {collecting ? (
              <CollectionResults key={JSON.stringify([env, id, run.actor])} env={env} run={run} rows={rows}
                controls={r => {
                  if (!canControl || (r.status !== "unconfirmed" && r.status !== "manual_intervention")) return msg.common.empty;
                  const ids = { targetId: r.id, stepId: r.stepId };
                  return <RowActions actions={[
                    { key: "rec", label: D.actions.reconcile, onClick: () => act.mutate({ action: "reconcile", ...ids }) },
                    { key: "ab", label: D.actions.abandon, danger: true,
                      onClick: () => setModal({ action: "abandon", label: D.actions.abandon, ...ids }) },
                  ]} />;
                }} />
            ) : (run.steps ?? []).map((st) => {
              const targetCols: Column<KernelRunTarget>[] = [
                { key: "tgt", title: D.targetCols.target, render: (_, r) => <Mono>{r.targetKey}</Mono> },
                { key: "kind", title: D.targetCols.kind, width: 100, render: (_, r) => <Tag>{r.targetKind}</Tag> },
                {
                  key: "st",
                  title: D.targetCols.status,
                  width: 132,
                  render: (_, r) => <StatusDot tone={execStatusTone(r.status)}>{ST[r.status] ?? r.status}</StatusDot>,
                },
                { key: "att", title: D.targetCols.attempts, width: 88, align: "right", render: (_, r) => `${r.attemptCount}/${r.maxAttempts}` },
                { key: "msg", title: D.targetCols.message, dataIndex: "errorMessage", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
                {
                  key: "ops",
                  title: msg.ops.runs.cols.actions,
                  width: 240,
                  render: (_, r) => (
                    <RowActions
                      actions={[
                        canControl && (r.status === "unconfirmed" || r.status === "manual_intervention")
                          ? { key: "rec", label: D.actions.reconcile, onClick: () => void act.mutateAsync({ action: "reconcile", targetId: r.id, stepId: st.id }) }
                          : false,
                        canControl && (r.status === "unconfirmed" || r.status === "manual_intervention")
                          ? {
                              key: "ok",
                              label: D.actions.confirmSucceeded,
                              onClick: () => setModal({ action: "confirm-succeeded", label: D.actions.confirmSucceeded, targetId: r.id, stepId: st.id }),
                            }
                          : false,
                        canControl && (r.status === "unconfirmed" || r.status === "manual_intervention")
                          ? {
                              key: "ab",
                              label: D.actions.abandon,
                              danger: true,
                              onClick: () => setModal({ action: "abandon", label: D.actions.abandon, targetId: r.id, stepId: st.id }),
                            }
                          : false,
                      ]}
                    />
                  ),
                },
              ];

              return (
                <VStack key={st.id} gap={8}>
                  <SectionTitle extra={<StatusDot tone={execStatusTone(st.status)}>{ST[st.status] ?? st.status}</StatusDot>}>
                    {st.name}
                  </SectionTitle>
                  <DataTable<KernelRunTarget>
                    columns={targetCols}
                    data={st.targets ?? []}
                    rowKey={(r) => r.id}
                    query={LOADED}
                    empty={{ title: msg.common.empty }}
                  />
                </VStack>
              );
            })}
          </VStack>
        </CardBody>
      </Pane>

      <ReasonModal
        open={modal !== null}
        title={modal ? D.rationaleTitle(modal.label) : ""}
        label={D.rationaleLabel}
        submitText={modal?.label ?? msg.common.ok}
        danger={modal?.action === "cancel" || modal?.action === "abandon"}
        min={1}
        submitting={act.isPending}
        onClose={() => setModal(null)}
        onSubmit={(text) => modal && act.mutateAsync({ action: modal.action, targetId: modal.targetId, stepId: modal.stepId, text })}
      />
    </SplitCard>
  );
}
