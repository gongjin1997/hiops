import { useState } from "react";
import { Checkbox, Flex } from "antd";
import { msg } from "@/i18n";
import { HexGrid, HexLegend } from "@/components/Hex/HexGrid";
import { statusOf } from "@/lib/status";
import type { ReleaseNodeTask } from "../api";
import { useGridView } from "./view";
import { counts, nodeName, progressGrid, progressState } from "./tasks";
import T from "./text.json";
import { CopyText, DataTable, DescriptionList, LOADED, NameLink, SectionTitle, Status, Time, type Column } from "@/foundation";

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
  // 再点一次高亮的节点回到全部节点；整行可点，点在节点名按钮上时只由按钮处理，避免切两次。
  const toggle = (id: string) => choose(active?.id === id ? "" : id);
  // 左栏 280：只放节点名和状态两列，单行，两列合计不超过 272 才不横向滚动；状态列放得下“结果待确认”；节点编号悬停看，进度和说明在选中后的节点信息里。
  const cols: Column<ReleaseNodeTask>[] = [
    {
      key: "name",
      title: D.nodeCols.node,
      width: 140,
      ellipsis: true,
      render: (_, n) => (
        <NameLink pressed={active?.id === n.id} onClick={() => toggle(n.id)}>
          {nodeName(n)}
        </NameLink>
      ),
    },
    {
      key: "state",
      title: D.nodeCols.status,
      width: 124,
      render: (_, n) => <Status domain="release" value={n.resultUncertain ? "uncertain" : n.status} />,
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
      onRow={n => ({ onClick: (e) => { if (!(e.target as HTMLElement).closest("button, a")) toggle(n.id); } })} empty={{ title: msg.common.empty }} />}
  </Flex>;
}

/** 选中节点后在日志上方列出它的进度、尝试次数和说明；回到整次发布：再点一次高亮的节点，或日志范围下拉选“全部节点”。 */
export function TaskFacts({ task }: { task: ReleaseNodeTask }) {
  // 节点名已经在左栏高亮、在日志范围里写着，这里不重复；六项排成两行三列。
  return <DescriptionList columns={3} items={[
    { label: D.nodeCols.status, value: <Status domain="release" value={task.resultUncertain ? "uncertain" : task.status} /> },
    { label: D.nodeCols.progress, value: task.progress + "%" },
    { label: D.nodeCols.attempt, value: task.attempt },
    { label: D.nodeCols.updatedAt, value: <Time value={task.updatedAt} /> },
    { label: T.task, value: <CopyText value={task.id} /> },
    { label: D.nodeCols.message, value: task.message || msg.common.empty },
  ]} />;
}
