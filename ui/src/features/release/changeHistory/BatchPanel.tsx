import { Skeleton, Flex, Tag } from "antd";
import { msg } from "@/i18n";
import type { ChangePlan } from "../api";
import type { Access } from "../catalog/access";
import { releaseStatusTone } from "../util";
import { useBatch } from "./read";
import type { Batch, Result } from "./model";
import M from "./messages.json";
import { DataTable, ErrorState, Hint, LOADED, Mono, Notice, rowExpansion, SectionTitle, StatusDot, Time, TIME_WIDTH, type Column } from "@/foundation";

const R = msg.release;
const D = msg.release.releases.detailPage.nodeCols;
const statusLabel = (status?: string) => status ? R.status[status] ?? status : msg.common.empty;
// 每台节点一行：节点、结果、说明、更新时间；它的事件在展开行里看（DESIGN.md 5.6 展开行），不再一台一个带边框的框。
function resultColumns(): Column<Result>[] {
  return [
    { key: "node", title: D.node, render: (_, { id, task }) =>
      <span title={id}>{task?.nodeName || id} <Hint>{task?.nodeName ? id : ""}</Hint></span> },
    { key: "state", title: D.status, width: 96, render: (_, { task }) => !task ? <Hint>{M.missingNode}</Hint> :
      task.resultUncertain ? <Tag>{M.uncertain}</Tag> : <StatusDot tone={releaseStatusTone(task.status)}>{statusLabel(task.status)}</StatusDot> },
    { key: "message", title: D.message, render: (_, { task }) => task?.message || msg.common.empty },
    { key: "at", title: D.updatedAt, width: TIME_WIDTH, render: (_, { task }) => task ? <Time value={task.updatedAt} /> : msg.common.empty },
  ];
}

function Events({ task, events }: Result) {
  return <Flex vertical gap={4}>
    {task && <Hint>{M.task} · {task.id}</Hint>}
    {events.length === 0 ? <Hint>{M.events} · {msg.common.empty}</Hint> :
      events.map(ev => <span key={ev.seq}><Hint><Time value={ev.createdAt} /> · {M.event} #{ev.seq}</Hint> · {ev.message || msg.common.empty}</span>)}
  </Flex>;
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
    <DataTable<Result> variant="inset" noFoot columns={resultColumns()} data={query.data.rows} rowKey={(r) => r.id} query={LOADED}
      expandable={rowExpansion<Result>({ show: M.showEvents, hide: M.hideEvents, name: (r) => r.task?.nodeName || r.id, render: (row) => <Events {...row} /> })}
      empty={{ title: M.missingNode }} />
  </Flex>;
}
