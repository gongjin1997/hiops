import { Skeleton, Flex, Tag } from "antd";
import { msg } from "@/i18n";
import type { ChangePlan } from "../api";
import type { Access } from "../catalog/access";
import { releaseStatusTone } from "../util";
import { useBatch } from "./read";
import type { Batch, Result } from "./model";
import M from "./messages.json";
import s from "../release.module.css";
import { ErrorState, Hint, Mono, Notice, SectionTitle, StatusDot, Time } from "@/foundation";

const R = msg.release;
const statusLabel = (status?: string) => status ? R.status[status] ?? status : msg.common.empty;
function NodeResult({ id, task, events }: Result) {
  return <div className={s.box}>
    <Flex gap={8} wrap align="center" justify="space-between">
      <strong>{task?.nodeName || msg.common.empty} · <Mono>{id}</Mono></strong>
      {task?.resultUncertain ? <Tag>{M.uncertain}</Tag> :
        task?.status && <StatusDot tone={releaseStatusTone(task.status)}>{statusLabel(task.status)}</StatusDot>}
    </Flex>
    {task ? <>
      <Hint>{M.task} · {task.id} · <Time value={task.updatedAt} /></Hint>
      <div>{M.result} · {statusLabel(task.status)} · {task.message || msg.common.empty}</div>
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
    <Mono>{ids.join(msg.common.listSep) || M.noNodes}</Mono>
  </Flex>;
  if (query.error) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />;
  if (!query.data) return <Skeleton active />;
  return <Flex vertical gap={12}>
    <Flex gap={8} wrap align="center" justify="space-between">
      <span>{M.release} · <Mono>{link.releaseId}</Mono></span>
      {query.data.status && <StatusDot tone={releaseStatusTone(query.data.status)}>{statusLabel(query.data.status)}</StatusDot>}
    </Flex>
    <SectionTitle>{M.planned} · {ids.length}</SectionTitle>
    {query.data.rows.map(row => <NodeResult key={row.id} {...row} />)}
  </Flex>;
}
