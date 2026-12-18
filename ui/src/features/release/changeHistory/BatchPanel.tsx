import { Skeleton, Flex } from "antd";
import { msg } from "@/i18n";
import type { ChangePlan } from "../api";
import type { Access } from "../catalog/access";
import { useBatch } from "./read";
import type { Batch, Result } from "./model";
import M from "./messages.json";
import { CopyText, DataTable, ErrorState, Hint, LOADED, Notice, rowExpansion, SectionTitle, Status, Time, TIME_WIDTH, type Column } from "@/foundation";

const D = msg.release.releases.detailPage.nodeCols;
// 每台节点一行：节点、结果、说明、更新时间；它的事件在展开行里看（DESIGN.md 5.6 展开行），不再一台一个带边框的框。
function resultColumns(): Column<Result>[] {
  return [
    // 32 位节点编号不整串显示：有节点名写节点名（悬停看编号），没有时短显编号并可复制。
    { key: "node", title: D.node, render: (_, { id, task }) =>
      task?.nodeName ? <span title={id}>{task.nodeName}</span> : <CopyText value={id} head={8} /> },
    { key: "state", title: D.status, width: 108, render: (_, { task }) => !task ? <Hint>{M.missingNode}</Hint> :
      <Status domain="release" value={task.resultUncertain ? "uncertain" : task.status} /> },
    { key: "message", title: D.message, render: (_, { task }) => task?.message || msg.common.empty },
    { key: "at", title: D.updatedAt, width: TIME_WIDTH, render: (_, { task }) => task ? <Time value={task.updatedAt} /> : msg.common.empty },
  ];
}

function Events({ task, events }: Result) {
  return <Flex vertical gap={4}>
    {task && <Hint>{M.task} · <CopyText value={task.id} head={8} /></Hint>}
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
    <DataTable<Result> variant="inset" noFoot columns={resultColumns()} data={query.data.rows} rowKey={(r) => r.id} query={LOADED}
      expandable={rowExpansion<Result>({ show: M.showEvents, hide: M.hideEvents, name: (r) => r.task?.nodeName || r.id, render: (row) => <Events {...row} /> })}
      empty={{ title: M.missingNode }} />
  </Flex>;
}
