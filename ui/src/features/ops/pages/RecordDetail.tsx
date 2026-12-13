// 检查和原生记录为只读回执，不传给执行内核，也不复用其控制命令。
import { Skeleton } from "antd";
import { Link } from "react-router";
import { usePermissions } from "@/lib/auth";
import { envHref } from "@/lib/env";
import { enc } from "@/lib/request/client";
import { Card, CardBody, CardHead } from "@/components/Card/Card";
import { CopyText, Person, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { ErrorState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { msg } from "@/i18n";
import { useCheckDetail, useRecordDetail } from "../api";
import type { RecordType } from "@/lib/executions/links";
import { execStatusTone } from "../util";

const C = msg.monitor.checks;
const R = msg.ops.runs;
const W = msg.release.workflows;
type Props = { env: string; id: string };

function Status({ status }: { status: string }) {
  const key = status === "passed" || status === "pass" ? "succeeded"
    : ["timeout", "error", "fail"].includes(status) ? "failed" : status;
  return <StatusDot tone={execStatusTone(key)}>{C.verdicts[status] ?? msg.ops.execStatus[key] ?? msg.common.empty}</StatusDot>;
}

export function CheckDetail({ env, id }: Props) {
  const query = useCheckDetail(env, id);
  const run = query.data;
  if (query.isLoading) return <Skeleton active />;
  if (query.error || !run) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <Card fill>
      <CardHead title={msg.shell.nav["monitor.checks"]} extra={<Status status={run.status} />} line />
      <CardBody scroll>
        <VStack gap={20}>
          <Descriptions items={[
            { label: W.runCols.id, value: <CopyText value={id} /> },
            { label: C.runCols.trigger, value: C.triggers[run.triggerType] },
            { label: C.runCols.passRate, value: run.passRate != null ? run.passRate + "%" : undefined },
            { label: R.cols.actor, value: <Person name={run.startedBy} /> },
            { label: R.cols.startedAt, value: <Time value={run.startedAt} /> },
            { label: R.cols.finishedAt, value: <Time value={run.finishedAt} /> },
            { label: C.runCols.summary, value: run.summary, span: "all" },
          ]} />
          {(run.results ?? []).map((result, index) => (
            <Descriptions key={result.id ?? index} items={[
              { label: C.cols.name, value: result.checkName },
              { label: R.cols.status, value: <Status status={result.verdict} /> },
              { label: R.detailPage.targetCols.attempts, value: result.attempt },
              { label: R.detailPage.targetCols.message, value: result.message, span: "all" },
            ]} />
          ))}
        </VStack>
      </CardBody>
    </Card>
  );
}

export function RecordDetail({ env, type, id }: Props & { type: RecordType }) {
  const query = useRecordDetail(env, type, id);
  const { has } = usePermissions(env);
  const data = query.data;
  if (query.isLoading) return <Skeleton active />;
  if (query.error || !data) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  const d = data.detail;
  const steps = type === "workflow_run" ? d.steps : undefined;
  const items = type === "engineering_run" ? d.items : undefined;
  return (
    <Card fill>
      <CardHead title={d.name || d.jobName || msg.ops.execType[type]} extra={<Status status={data.status} />} line />
      <CardBody scroll>
        <VStack gap={20}>
          <Descriptions items={[
            { label: R.cols.type, value: msg.ops.execType[type] },
            { label: W.runCols.id, value: <CopyText value={id} /> },
            { label: R.cols.actor, value: <Person name={d.actor || d.owner} /> },
            d.revision !== undefined && { label: W.detailPage.facts.revision, value: d.revision },
            { label: R.cols.startedAt, value: <Time value={d.startedAt} /> },
            { label: R.cols.finishedAt, value: <Time value={d.endedAt} /> },
          ]} />
          {(steps || items) && (
            <SectionTitle extra={steps && has("flow.workflow:read") && (
              <Link className="hi-link" to={envHref(env, `release/workflows/runs/${enc(id)}`)}>{msg.shell.nav["release.workflows"]}</Link>
            )}>{W.detailPage.stepsTitle}</SectionTitle>
          )}
          {steps?.map((step) => (
            <Descriptions key={step.key} items={[
              { label: W.detailPage.stepCols.key, value: step.key },
              { label: R.cols.status, value: <Status status={step.status} /> },
              { label: W.detailPage.stepCols.reason, value: step.reason, span: 2 },
            ]} />
          ))}
          {items?.map((item) => (
            <Descriptions key={item.position} items={[
              { label: R.cols.object, value: <CopyText value={item.serviceId} /> },
              { label: R.cols.status, value: <Status status={item.status} /> },
            ]} />
          ))}
        </VStack>
      </CardBody>
    </Card>
  );
}
