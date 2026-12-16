import { Skeleton } from "antd";
import { msg } from "@/i18n";
import { Mono, Time } from "@/components/Display/Display";
import { HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import type { ChangePlan } from "../api";
import type { Access } from "../catalog/access";
import { releaseStatusTone } from "../util";
import { useBatch } from "./read";
import type { Batch, Result } from "./model";
import M from "./messages.json";
import s from "../release.module.css";

const R = msg.release;
const statusLabel = (status?: string) => status ? R.status[status] ?? status : msg.common.empty;
function NodeResult({ id, task, events }: Result) {
  return <div className={s.box}>
    <HStack justify="between">
      <strong>{task?.nodeName || msg.common.empty} · <Mono>{id}</Mono></strong>
      {task?.resultUncertain ? <Tag>{M.uncertain}</Tag> :
        task?.status && <StatusDot tone={releaseStatusTone(task.status)}>{statusLabel(task.status)}</StatusDot>}
    </HStack>
    {task ? <>
      <Sub>{M.task} · {task.id} · <Time value={task.updatedAt} /></Sub>
      <div>{M.result} · {statusLabel(task.status)} · {task.message || msg.common.empty}</div>
      {events.length === 0 ? <Sub>{M.events} · {msg.common.empty}</Sub> :
        events.map(ev => <div key={ev.seq}>
          <Sub><Time value={ev.createdAt} /> · {M.event} #{ev.seq}</Sub> · {ev.message || msg.common.empty}
        </div>)}
    </> : <Sub>{M.missingNode}</Sub>}
  </div>;
}

export function BatchPanel({ access, plan, batch }: { access: Access; plan: ChangePlan; batch: Batch }) {
  const query = useBatch(access, plan, batch);
  const { link, ids } = batch;
  if (batch.ambiguous) return <Notice type="warning">{M.unavailable}</Notice>;
  if (!link) return <VStack gap={12}>
    <Notice>{M.none}</Notice>
    <SectionTitle>{M.planned}</SectionTitle>
    <Mono>{ids.join(msg.common.listSep) || M.noNodes}</Mono>
  </VStack>;
  if (query.error) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  if (!query.data) return <Skeleton active />;
  return <VStack gap={12}>
    <HStack justify="between">
      <span>{M.release} · <Mono>{link.releaseId}</Mono></span>
      {query.data.status && <StatusDot tone={releaseStatusTone(query.data.status)}>{statusLabel(query.data.status)}</StatusDot>}
    </HStack>
    <SectionTitle>{M.planned} · {ids.length}</SectionTitle>
    {query.data.rows.map(row => <NodeResult key={row.id} {...row} />)}
  </VStack>;
}
