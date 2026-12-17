import { Skeleton, Flex } from "antd";
import { msg } from "@/i18n";
import { statusOf } from "@/lib/status";
import type { ChangePlan } from "../api";
import type { Access } from "../catalog/access";
import { useBatch } from "./read";
import type { Batch, Result } from "./model";
import M from "./messages.json";
import s from "../release.module.css";
import { CopyText, ErrorState, Hint, Notice, SectionTitle, Status, StatusBadge, Time } from "@/foundation";

function NodeResult({ id, task, events }: Result) {
  return <div className={s.batchRow}>
    <Flex gap={8} wrap align="center" justify="space-between">
      <Flex gap={8} wrap align="center">
        <strong>{task?.nodeName || msg.common.empty}</strong>
        <CopyText value={id} head={8} />
      </Flex>
      {task?.resultUncertain ? <StatusBadge domain="release" value="uncertain" /> :
        task?.status && <Status domain="release" value={task.status} />}
    </Flex>
    {task ? <>
      <Hint>{M.task} · <CopyText value={task.id} head={8} /> · <Time value={task.updatedAt} /></Hint>
      <div>{M.result} · {statusOf("release", task.status).label} · {task.message || msg.common.empty}</div>
      {events.length === 0 ? <Hint>{M.events} · {msg.common.empty}</Hint> :
        events.map(ev => <div key={ev.seq}>
          <Hint><Time value={ev.createdAt} /> · {M.event} #{ev.seq}</Hint> · {ev.message || msg.common.empty}
        </div>)}
    </> : <Hint>{M.missingNode}</Hint>}
  </div>;
}

export function BatchPanel({ access, plan, batch }: { access: Access; plan: ChangePlan; batch: Batch }) {
  const query = useBatch(access, plan, batch);
  const { link, ids } = batch;
  if (batch.ambiguous) return <Notice type="warning">{M.unavailable}</Notice>;
  if (!link) return <Flex vertical gap={12}>
    <Notice>{M.none}</Notice>
    <SectionTitle>{M.planned}</SectionTitle>
    {ids.length ? <Flex gap={8} wrap>{ids.map(id => <CopyText key={id} value={id} head={8} />)}</Flex> : <Hint>{M.noNodes}</Hint>}
  </Flex>;
  if (query.error) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  if (!query.data) return <Skeleton active />;
  return <Flex vertical gap={12}>
    <Flex gap={8} wrap align="center" justify="space-between">
      <Flex gap={6} wrap align="center">
        <span>{M.release} ·</span>
        <CopyText value={link.releaseId} head={8} />
      </Flex>
      {query.data.status && <Status domain="release" value={query.data.status} />}
    </Flex>
    <SectionTitle>{M.planned} · {ids.length}</SectionTitle>
    {query.data.rows.map(row => <NodeResult key={row.id} {...row} />)}
  </Flex>;
}
