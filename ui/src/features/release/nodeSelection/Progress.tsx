import { useState } from "react";
import { Button, Checkbox, Progress } from "antd";
import { msg } from "@/i18n";
import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Time } from "@/components/Display/Display";
import { HexGrid, HexLegend } from "@/components/Hex/HexGrid";
import { HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { StatusDot, Tag } from "@/components/Status/Status";
import type { ReleaseNodeTask } from "../api";
import { releaseStatusTone } from "../util";
import { useGridView } from "./view";
import { counts, nodeName, progressGrid, progressState } from "./tasks";
import T from "./text.json";
import s from "./nodes.module.css";

const D = msg.release.releases.detailPage;
const ST = msg.release.status;
export function NodeProgress({ nodes, active, group, choose }: {
  nodes: ReleaseNodeTask[]; active?: ReleaseNodeTask; group: string; choose: (id: string) => void;
}) {
  const view = useGridView(progressGrid(nodes.length), T.progress);
  const [onlyBad, setOnlyBad] = useState(false);
  const [badFirst, setBadFirst] = useState(false);
  const selected = new Set(active ? [active.id] : []);
  const items = nodes.map(n => ({
    id: n.id, name: nodeName(n) + (n.resultUncertain ? " · " + D.uncertain : ""), state: progressState(n.status),
    why: [n.resultUncertain && T.uncertain, ST[n.status] ?? n.status, n.progress + "%", n.message].filter(Boolean).join(" · "),
  }));
  const cols: Column<ReleaseNodeTask>[] = [
    { key: "name", title: D.nodeCols.node, render: (_, n) => <button type="button" className={s.name}
      aria-pressed={active?.id === n.id} onClick={() => choose(n.id)}>{nodeName(n)}</button> },
    { key: "state", title: D.nodeCols.status, priority: 1, width: 110, render: (_, n) =>
      <><StatusDot tone={releaseStatusTone(n.status)}>{ST[n.status] ?? n.status}</StatusDot>{n.resultUncertain && <Tag>{D.uncertain}</Tag>}</> },
    { key: "progress", title: D.nodeCols.progress, priority: 1, width: 110,
      render: (_, n) => <Progress percent={n.progress} size="small" status={n.status === "failed" ? "exception" : "normal"} /> },
  ];
  return <VStack gap={12}>
    <HStack justify="between"><SectionTitle>{D.nodesTitle} · {nodes.length}</SectionTitle>{view.switcher}</HStack>
    {view.hex ? <>
      <HexLegend mode="run" counts={counts(items)} hidden={view.hidden} labels={T.progress} onToggle={view.toggle} />
      <HStack>
        <Checkbox checked={onlyBad} onChange={e => setOnlyBad(e.target.checked)}>{T.onlyBad}</Checkbox>
        <Checkbox checked={badFirst} onChange={e => setBadFirst(e.target.checked)}>{T.badFirst}</Checkbox>
      </HStack>
      <HexGrid mode="run" ariaLabel={T.progressLabel} groups={[{ key: "release", name: group, items }]}
        labels={T.progress} hint={T.show} badLabel={T.progress.err} onlyBad={onlyBad} badFirst={badFirst}
        selected={selected} hidden={view.hidden} onOpen={item => choose(item.id)}
        onSelect={ids => choose([...ids].find(id => id !== active?.id) ?? "")} />
    </> : <DataTable inset noFoot density="compact" columns={cols} data={nodes} query={LOADED} rowKey={n => n.id}
      onRow={n => ({ onClick: () => choose(n.id) })} empty={{ title: msg.common.empty }} />}
  </VStack>;
}

export function TaskCard({ task, clear }: { task: ReleaseNodeTask; clear: () => void }) {
  return <div className={s.detail}>
    <HStack justify="between"><strong>{nodeName(task)}</strong>
      <Button size="small" onClick={clear}>{T.allEvents}</Button></HStack>
    <HStack>
      <StatusDot tone={releaseStatusTone(task.status)}>{ST[task.status] ?? task.status}</StatusDot>
      {task.resultUncertain && <Tag>{D.uncertain}</Tag>}
      {task.progress}% · {D.nodeCols.attempt} {task.attempt}
      <Time value={task.updatedAt} />
    </HStack>
    <Sub>{T.task} <CopyText value={task.id} /> · {D.nodeCols.message} {task.message || msg.common.empty}</Sub>
  </div>;
}
