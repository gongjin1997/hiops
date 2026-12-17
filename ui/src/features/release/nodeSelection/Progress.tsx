import { useState } from "react";
import { Button, Checkbox, Flex, Progress } from "antd";
import { msg } from "@/i18n";
import { HexGrid, HexLegend } from "@/components/Hex/HexGrid";
import { statusOf } from "@/lib/status";
import type { ReleaseNodeTask } from "../api";
import { useGridView } from "./view";
import { counts, nodeName, progressGrid, progressState } from "./tasks";
import T from "./text.json";
import s from "./nodes.module.css";
import { CopyText, DataTable, Hint, LOADED, NameLink, SectionTitle, Status, StatusBadge, Time, type Column } from "@/foundation";

const D = msg.release.releases.detailPage;
export function NodeProgress({ nodes, active, group, choose }: {
  nodes: ReleaseNodeTask[]; active?: ReleaseNodeTask; group: string; choose: (id: string) => void;
}) {
  const view = useGridView(progressGrid(nodes.length), T.progress);
  const [onlyBad, setOnlyBad] = useState(false);
  const [badFirst, setBadFirst] = useState(false);
  const selected = new Set(active ? [active.id] : []);
  const items = nodes.map(n => ({
    id: n.id,
    name: nodeName(n) + (n.resultUncertain ? " · " + D.uncertain : ""),
    state: progressState(n.status),
    why: [
      n.resultUncertain && T.uncertain,
      statusOf("release", n.resultUncertain ? "uncertain" : n.status).label,
      n.progress + "%",
      n.message,
    ].filter(Boolean).join(" · "),
  }));
  const cols: Column<ReleaseNodeTask>[] = [
    {
      key: "name",
      title: D.nodeCols.node,
      ellipsis: true,
      render: (_, n) => (
        <NameLink pressed={active?.id === n.id} onClick={() => choose(n.id)}>
          {nodeName(n)}
        </NameLink>
      ),
    },
    {
      key: "state",
      title: D.nodeCols.status,
      width: 108,
      render: (_, n) => <Status domain="release" value={n.resultUncertain ? "uncertain" : n.status} />,
    },
    {
      key: "progress",
      title: D.nodeCols.progress,
      width: 96,
      render: (_, n) => <Progress percent={n.progress} size="small" status={n.status === "failed" ? "exception" : "normal"} />,
    },
  ];
  return <Flex vertical gap={12}>
    <Flex gap={8} wrap align="center" justify="space-between"><SectionTitle>{D.nodesTitle} · {nodes.length}</SectionTitle>{view.switcher}</Flex>
    {view.hex ? <>
      <HexLegend mode="run" counts={counts(items)} hidden={view.hidden} labels={T.progress} onToggle={view.toggle} />
      <Flex gap={8} wrap align="center">
        <Checkbox checked={onlyBad} onChange={e => setOnlyBad(e.target.checked)}>{T.onlyBad}</Checkbox>
        <Checkbox checked={badFirst} onChange={e => setBadFirst(e.target.checked)}>{T.badFirst}</Checkbox>
      </Flex>
      <HexGrid mode="run" ariaLabel={T.progressLabel} groups={[{ key: "release", name: group, items }]}
        labels={T.progress} hint={T.show} badLabel={T.progress.err} onlyBad={onlyBad} badFirst={badFirst}
        selected={selected} hidden={view.hidden} onOpen={item => choose(item.id)}
        onSelect={ids => choose([...ids].find(id => id !== active?.id) ?? "")} />
    </> : <DataTable variant="inset" noFoot density="compact" columns={cols} data={nodes} query={LOADED} rowKey={n => n.id}
      onRow={n => ({ onClick: () => choose(n.id) })} empty={{ title: msg.common.empty }} />}
  </Flex>;
}

export function TaskCard({ task, clear }: { task: ReleaseNodeTask; clear: () => void }) {
  return <div className={s.detail}>
    <Flex gap={8} wrap align="center" justify="space-between">
      <Flex gap={8} wrap align="center">
        <strong>{nodeName(task)}</strong>
        <CopyText value={task.nodeId} head={8} />
      </Flex>
      <Button size="small" onClick={clear}>{T.allEvents}</Button>
    </Flex>
    <Flex gap={8} wrap align="center">
      <StatusBadge domain="release" value={task.resultUncertain ? "uncertain" : task.status} />
      {task.progress}% · {D.nodeCols.attempt} {task.attempt}
      <Time value={task.updatedAt} />
    </Flex>
    <Hint>{T.task} <CopyText value={task.id} head={8} /> · {D.nodeCols.message} {task.message || msg.common.empty}</Hint>
  </div>;
}
