// 编排运行详情（DESIGN.md 7.14，P7）：展示各步骤状态、关联发布/变更链接与事件日志，支持重试失败步骤、续跑与终止。
import { useMemo, useState } from "react";
import { Link, useParams } from "react-router";
import { Button, Input, Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { ObjectPanel } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { LogViewer } from "@/components/Log/LogViewer";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormModal } from "@/components/Overlay/Forms";
import { EmptyState, ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { releaseKeys, useWorkflowRun, workflowRunAction, type FlowStepRow } from "../api";
import { flowEventsToLogLines, flowStateTone } from "../util";
import s from "../release.module.css";

const W = msg.release.workflows;
const D = W.detailPage;
const ST = msg.release.status;
const READY_QUERY = { isLoading: false, isFetching: false, error: null, refetch: () => undefined };

export function WorkflowRunDetailPage() {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const { id } = useParams<{ id: string }>();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const canExec = perms.has("flow.workflow:execute");

  const query = useWorkflowRun(env, id);
  const [modal, setModal] = useState<{ action: "cancel" | "retry" | "resume"; label: string } | null>(null);
  const [reason, setReason] = useState("");

  const act = useAction(
    ({ action, text, confirmEnvironment }: { action: "cancel" | "retry" | "resume"; text: string; confirmEnvironment?: string }) =>
      workflowRunAction(env, id ?? "", action, { reason: text, confirmEnvironment }),
    {
      invalidate: [releaseKeys.workflowRun(env, id ?? ""), releaseKeys.workflows(env)],
      success: D.actionDone,
      onSuccess: () => {
        setModal(null);
        setReason("");
      },
    },
  );

  const logLines = useMemo(() => flowEventsToLogLines(query.data?.events ?? []), [query.data?.events]);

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

  const { run, steps } = query.data;
  const running = run.state === "running" || run.state === "cancelling";

  const stepCols: Column<FlowStepRow>[] = [
    { key: "k", title: D.stepCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
    { key: "kind", title: D.stepCols.kind, width: 132, render: (_, r) => <Tag>{W.stepKinds[r.kind] ?? r.kind}</Tag> },
    {
      key: "st",
      title: D.stepCols.state,
      width: 112,
      render: (_, r) => <StatusDot tone={flowStateTone(r.state)}>{ST[r.state] ?? r.state}</StatusDot>,
    },
    {
      key: "ref",
      title: D.stepCols.ref,
      width: 160,
      render: (_, r) => {
        if (r.releaseId) return <Link to={envHref(env, `release/releases/${enc(r.releaseId)}`)}><Mono>{r.releaseId}</Mono></Link>;
        if (r.changeId) return <Link to={envHref(env, `release/changes/${enc(r.changeId)}`)}><Mono>{r.changeId}</Mono></Link>;
        return msg.common.empty;
      },
    },
    { key: "reason", title: D.stepCols.reason, dataIndex: "reason", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
  ];

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={run.spec?.name || run.id}
          meta={<StatusDot tone={flowStateTone(run.state)}>{ST[run.state] ?? run.state}</StatusDot>}
          facts={[
            { label: D.facts.revision, value: <Mono>v{run.revision}</Mono> },
            { label: D.facts.owner, value: <Person name={run.owner} /> },
            { label: D.facts.createdAt, value: <Time value={run.createdAt} /> },
          ]}
        />
      </Pane>

      <Pane>
        <CardHead
          title={run.spec?.name || run.id}
          line
          extra={
            <HStack>
              {canExec && (run.state === "failed" || run.state === "running") && (
                <>
                  <Button onClick={() => setModal({ action: "retry", label: D.retry })}>{D.retry}</Button>
                  <Button type="primary" onClick={() => setModal({ action: "resume", label: D.resume })}>{D.resume}</Button>
                </>
              )}
              {canExec && running && (
                <Button danger onClick={() => setModal({ action: "cancel", label: D.cancel })}>
                  {D.cancel}
                </Button>
              )}
            </HStack>
          }
        />

        <CardBody scroll>
          <VStack gap={16}>
            <SectionTitle>{D.stepsTitle}</SectionTitle>
            <DataTable<FlowStepRow> columns={stepCols} data={steps} rowKey={(r) => r.key} query={READY_QUERY} empty={{ title: msg.common.empty }} />

            <SectionTitle>{D.eventsTitle}</SectionTitle>
            {logLines.length === 0 ? (
              <EmptyState title={D.noEvents} />
            ) : (
              <LogViewer lines={logLines} running={running} bordered filename={`workflow-${run.id}.log`} ariaLabel={D.eventsTitle} />
            )}
          </VStack>
        </CardBody>
      </Pane>

      <FormModal
        open={modal !== null}
        title={modal?.label ?? ""}
        submitText={modal?.label ?? msg.common.ok}
        submitting={act.isPending}
        onClose={() => {
          setModal(null);
          setReason("");
        }}
        onSubmit={() => {
          if (!modal || reason.trim().length < 2) return;
          const text = reason.trim();
          if (prod.isProd && modal.action !== "cancel") {
            void confirm({
              title: D.prodActionTitle(modal.label, run.spec?.name || run.id),
              content: D.prodActionBody,
              okText: modal.label,
              ...prod.confirmProps,
              onOk: () => act.mutateAsync({ action: modal.action, text, confirmEnvironment: prod.confirmEnvironment }),
            });
            return;
          }
          void act.mutateAsync({ action: modal.action, text });
        }}
      >
        <Input.TextArea rows={3} value={reason} onChange={(e) => setReason(e.target.value)} placeholder={D.reasonLabel} />
      </FormModal>
    </SplitCard>
  );
}
