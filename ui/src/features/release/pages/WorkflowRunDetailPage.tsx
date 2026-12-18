// 编排运行详情（docs/design/页面设计.md 7.14，P7）：展示各步骤状态、关联发布/变更链接与事件日志，支持逐步决定人工检查点、重试失败步骤、续跑与终止。
import { useEffect, useRef, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { Button, Skeleton, Tag, Flex, Typography } from "antd";
import { msg } from "@/i18n";
import { usePageCrumbs } from "@/lib/page/meta";
import { LogViewer } from "@/components/Log/LogViewer";
import { envHref, productionConfirmMeta, useRequiredEnvId } from "@/lib/env";
import { enc } from "@/lib/request/client";
import type { FlowStepRow } from "../api";
import { useRunAccess, type RunAccess } from "../checkpoint/access";
import { denied, useRun } from "../checkpoint/useRun";
import { lastEvent, validRun, waiting } from "../checkpoint/rules";
import { DecisionDialog } from "../checkpoint/DecisionDialog";
import L from "../checkpoint/messages.json";
import { flowEventsToLogLines, flowStateTone } from "../util";
import s from "../release.module.css";
import { type Column, CopyText, DataTable, EmptyState, ErrorState, ForbiddenState, LOADED, Mono, Notice, ObjectSummary, PageLoading, Panel, Person, ReasonModal, SplitPanel, StatusDot, Time, useConfirm } from "@/foundation";

const W = msg.release.workflows;
const D = W.detailPage;
const ST = msg.release.status;

export function WorkflowRunDetailPage() {
  const env = useRequiredEnvId();
  const { id = "" } = useParams<{ id: string }>();
  const { access, loading } = useRunAccess(env, id);
  if (loading) return <PageLoading />;
  if (!access) return <ForbiddenState description={L.denied} />;
  return <RunDetail key={access.key} access={access} />;
}

function LocatedStep({ step }: { step: string }) {
  const target = useRef<HTMLSpanElement>(null);
  useEffect(() => {
    target.current?.focus({ preventScroll: true });
    target.current?.scrollIntoView?.({ block: "center" });
  }, [step]);
  return <span ref={target} tabIndex={-1}><Tag><Mono>{step}</Mono></Tag></span>;
}

function RunDetail({ access }: { access: RunAccess }) {
  const { env, id, execute: canExec } = access;
  const prod = productionConfirmMeta(access.current, env);
  const confirm = useConfirm();
  const [params] = useSearchParams();
  const keys = params.getAll("step");
  const act = useRun(access);
  const { query, choice, result, busy, locked } = act;
  const named = query.data?.run;
  usePageCrumbs([named && { label: named.spec?.name || named.id }]);
  const [modal, setModal] = useState<{ action: "cancel" | "retry" | "resume"; label: string } | null>(null);

  if (query.isLoading) {
    return (
      <SplitPanel
        side={<div className={s.pad}><Skeleton active /></div>}
      >
        <div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div>
      </SplitPanel>
    );
  }
  if (act.invalid || denied(query.error)) return <ForbiddenState description={L.denied} />;
  const data = query.data;
  if (query.error || !validRun(data, id)) {
    return <ErrorState error={null} title={result?.uncertain ? L.unknown : L.invalid} onRetry={() => void act.refresh()} />;
  }

  const { run, steps } = data;
  const logLines = flowEventsToLogLines(data.events);
  const running = run.state === "running" || run.state === "cancelling";

  const requested = canExec && keys.length === 1 && waiting(data, keys[0]) ? keys[0] : undefined;
  const stepCols: Column<FlowStepRow>[] = [
    { key: "k", title: D.stepCols.key, render: (_, r) => r.key === requested ? <LocatedStep step={r.key} /> : <Mono>{r.key}</Mono> },
    { key: "kind", title: D.stepCols.kind, width: 112, render: (_, r) => <Tag>{W.stepKinds[r.kind] ?? r.kind}</Tag> },
    {
      key: "st",
      title: D.stepCols.state,
      width: 96,
      render: (_, r) => <StatusDot tone={flowStateTone(r.state)}>{ST[r.state] ?? r.state}</StatusDot>,
    },
    {
      key: "ref",
      title: D.stepCols.ref,
      width: 144,
      render: (_, r) => {
        if (r.releaseId) return <Link to={envHref(env, `release/releases/${enc(r.releaseId)}`)}><Mono>{r.releaseId}</Mono></Link>;
        if (r.changeId) return <Link to={envHref(env, `release/changes/${enc(r.changeId)}`)}><Mono>{r.changeId}</Mono></Link>;
        return msg.common.empty;
      },
    },
    { key: "reason", title: D.stepCols.reason, dataIndex: "reason", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
  ];

  if (canExec && steps.some(row => waiting(data, row.key))) {
    stepCols.push({
      key: "actions", width: 96, title: L.action,
      render: (_, row) => waiting(data, row.key) ? <Flex gap={8} align="center">
        {(["approve", "reject"] as const).map(action =>
          <Button type="link" size="small" key={action} danger={action === "reject"} disabled={locked}
            onClick={() => act.choose({ action, key: row.key, revision: run.revision, since: lastEvent(data, row.key) })}>
            {L[action]}
          </Button>)}
      </Flex> : msg.common.empty,
    });
  }

  return (
    <>
      <SplitPanel
        side={<ObjectSummary
          name={run.spec?.name || run.id}
          meta={<StatusDot tone={flowStateTone(run.state)}>{ST[run.state] ?? run.state}</StatusDot>}
          facts={[
            { label: W.runCols.id, value: <CopyText value={run.id} /> },
            { label: D.facts.revision, value: <Mono>v{run.revision}</Mono> },
            { label: D.facts.owner, value: <Person name={run.owner} /> },
            { label: D.facts.createdAt, value: <Time value={run.createdAt} /> },
          ]}
        />}
      >
        {/* 右栏（执行详情 P7）：卡片头是步骤状态和运行的操作，日志撑满下面的高度，标题放在日志工具条里。 */}
        <Panel
          variant="plain"
          padding="none"
          title={D.stepsTitle}
          extra={
            <Flex gap={8} wrap align="center">
              {canExec && (run.state === "failed" || run.state === "running") && (
                <>
                  <Button disabled={locked} onClick={() => setModal({ action: "retry", label: D.retry })}>{D.retry}</Button>
                  <Button type="primary" disabled={locked} onClick={() => setModal({ action: "resume", label: D.resume })}>{D.resume}</Button>
                </>
              )}
              {canExec && running && (
                <Button danger disabled={locked} onClick={() => setModal({ action: "cancel", label: D.cancel })}>
                  {D.cancel}
                </Button>
              )}
            </Flex>
          }
        >
          <Flex vertical className={s.logPane}>
            <Flex vertical gap={16} className="hi-pad">
              {result && <Notice type={result.type} action={result.uncertain &&
                <Button size="small" loading={query.isFetching} onClick={() => void act.refresh()}>{L.refresh}</Button>}>
                {result.text}
              </Notice>}
              {keys.length > 0 && !requested && !result && <Notice type="warning">{L.changed}</Notice>}
              <DataTable<FlowStepRow> variant="inset" noFoot columns={stepCols} data={steps} rowKey={(r) => r.key} query={LOADED} empty={{ title: msg.common.empty }} />
            </Flex>
            {logLines.length === 0 ? (
              <EmptyState title={D.noEvents} />
            ) : (
              <LogViewer lines={logLines} running={running} filename={`workflow-${run.id}.log`} ariaLabel={D.eventsTitle}
                title={<Typography.Text strong>{D.eventsTitle}</Typography.Text>} />
            )}
          </Flex>
        </Panel>
      </SplitPanel>
      {choice && <DecisionDialog choice={choice} data={data} error={act.error}
        busy={busy} refreshing={query.isFetching} onClose={act.close}
        submit={reason => void act.submit({ action: choice.action, key: choice.key, reason }, choice)} />}
      <ReasonModal
        open={modal !== null}
        title={modal?.label ?? ""}
        placeholder={D.reasonLabel}
        submitText={modal?.label ?? msg.common.ok}
        danger={modal?.action === "cancel"}
        submitting={busy || (modal !== null && query.isFetching)}
        onClose={() => setModal(null)}
        onSubmit={(text) => {
          if (!modal || locked) return;
          const perform = (confirmEnvironment?: string) => {
            setModal(null);
            return act.submit({ action: modal.action, reason: text, confirmEnvironment });
          };
          if (prod.isProd && modal.action !== "cancel") {
            return confirm({
              title: D.prodActionTitle(modal.label, run.spec?.name || run.id),
              content: D.prodActionBody,
              okText: modal.label,
              ...prod.confirmProps,
              onOk: () => perform(prod.confirmEnvironment),
            });
          }
          return perform();
        }}
      />
    </>
  );
}
