// DESIGN 7.12. Only persisted decisions, batch links and release task results carry evidence.
import { useParams, useSearchParams } from "react-router";
import { Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { CopyText, Mono, Person, Time } from "@/components/Display/Display";
import { Descriptions, ObjectPanel, Timeline } from "@/components/Info/Info";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { ErrorState, ForbiddenState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { StepTree } from "@/components/StepTree/StepTree";
import { useRequiredEnvId } from "@/lib/env";
import type { ChangeDecision } from "../api";
import { useAccess, type Access } from "../catalog/access";
import { BatchPanel } from "../changeHistory/BatchPanel";
import { decisions, title } from "../changeHistory/model";
import { useArchive } from "../changeHistory/read";
import M from "../changeHistory/messages.json";
import { changeStateTone } from "../util";
import s from "../release.module.css";

const C = msg.release.changes;
const D = C.detailPage;
const ST = msg.release.changeState;
const empty = msg.common.empty;

function Records({ rows, missing }: { rows: ChangeDecision[]; missing: string }) {
  return rows.length ? <Timeline items={rows.map(h => ({
    key: String(h.revision),
    what: <VStack gap={4}>
      <strong>{title(h.action) || empty} · {h.actor || empty}</strong>
      <span>{M.reason} · {h.reason || empty}</span>
    </VStack>,
    when: <>r{h.revision} · <Time value={h.at} /></>,
    tone: h.action === "reject" || h.action === "cancel" ? "error" : "neutral",
  }))} /> : <Notice>{missing}</Notice>;
}

export function ChangeDetailPage() {
  const env = useRequiredEnvId();
  const { id } = useParams<{ id: string }>();
  const access = useAccess(env);
  if (!access || !id) return <ForbiddenState />;
  return <Archive key={access.key + id} access={access} id={id} />;
}

function Archive({ access, id }: { access: Access; id: string }) {
  const query = useArchive(access, id);
  const [params] = useSearchParams();
  const active = params.get("stage") || "submit";
  if (query.error) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  if (!query.data) return <SplitCard>
    <Pane width="side"><div className={s.pad}><Skeleton active /></div></Pane>
    <Pane><div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div></Pane>
  </SplitCard>;
  const { plan, history, planned } = query.data;
  const { spec } = plan;
  const stages = [
    { key: "submit", label: M.submit },
    { key: "approval", label: M.approval },
    ...planned.map(batch => ({ key: "batch-" + (batch.index + 1), label: C.batchLabel(batch.index), batch })),
    { key: "acceptance", label: M.acceptance },
    { key: "history", label: M.all },
  ];
  const stage = stages.find(item => item.key === active);
  return <SplitCard>
    <Pane width="side">
      <ObjectPanel name={spec?.name || plan.id}
        meta={plan.state && <StatusDot tone={changeStateTone(plan.state)}>{M.state} · {ST[plan.state] ?? plan.state}</StatusDot>}
        facts={[
          { label: M.id, value: <CopyText value={plan.id} /> },
          { label: D.facts.app, value: spec?.application },
          { label: D.facts.targetEnv, value: spec?.environment },
          { label: D.facts.requester, value: <Person name={plan.requesterName || plan.requester} /> },
          { label: D.facts.revision, value: plan.revision ? "r" + plan.revision : empty },
          { label: D.facts.createdAt, value: <Time value={plan.createdAt} /> },
        ]} />
      <StepTree active={active} label={M.scope} items={stages.map(item => ({
        key: item.key, label: item.label, level: 1, state: "available", to: "?stage=" + item.key,
      }))} />
    </Pane>
    <Pane>
      <CardHead title={stage?.label || M.details} line extra={<Mono>{plan.id}</Mono>} />
      <CardBody scroll key={active}>
        <VStack gap={20}>
          <Notice>{D.readOnlyNote}</Notice>
          {!stage ? <Notice type="warning">{M.missingPhase}</Notice> :
            "batch" in stage ? <BatchPanel access={access} plan={plan} batch={stage.batch} /> :
            active === "submit" ? <>
              <Descriptions columns={2} items={[
                { label: M.rationale, value: spec?.rationale, span: "all" },
                { label: M.artifact, value: <CopyText value={spec?.artifactId} /> },
                { label: M.config, value: <CopyText value={spec?.configVersionId} /> },
                { label: M.batchTotal, value: spec?.batches?.length ?? empty },
                { label: M.type, value: plan.planKind },
              ]} />
              <Records rows={decisions(history, "submit")} missing={M.noSubmit} />
            </> : active === "approval" ? <>
              <SectionTitle>{M.review}</SectionTitle>
              <Records rows={decisions(history, "approval")} missing={M.noDecision} />
            </> : active === "acceptance" ? <>
              <Descriptions columns={1} items={[{ label: M.criteria, value: spec?.acceptance }]} />
              <SectionTitle>{M.actual}</SectionTitle>
              <Records rows={decisions(history, "acceptance")} missing={M.noAcceptance} />
            </> : <Records rows={history} missing={D.noHistory} />}
        </VStack>
      </CardBody>
    </Pane>
  </SplitCard>;
}
