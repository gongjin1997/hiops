// 分批变更详情（DESIGN.md 7.12，P3 / W06）：只读查看历史变更的批次关联发布状态与操作历史时间线。
import { useNavigate, useParams } from "react-router";
import { Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { ObjectPanel, Timeline } from "@/components/Info/Info";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { EmptyState, ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { enc } from "@/lib/request/client";
import { useChange, type ChangeBatch } from "../api";
import { changeStateTone, releaseStatusTone } from "../util";
import s from "../release.module.css";

const C = msg.release.changes;
const D = C.detailPage;
const ST = msg.release.changeState;
const RST = msg.release.status;
const READY_QUERY = { isLoading: false, isFetching: false, error: null, refetch: () => undefined };

export function ChangeDetailPage() {
  const env = useRequiredEnvId();
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const query = useChange(env, id);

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
        <CardHead title={plan.spec?.name || plan.id} line />
        <CardBody scroll>
          <VStack gap={20}>
            <Notice type="info">{D.readOnlyNote}</Notice>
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
    </SplitCard>
  );
}
