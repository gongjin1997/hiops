import { useState } from 'react'

import { msg } from '@/i18n'
import { HexGrid, HexLegend } from '@/domain/Hex/HexGrid'
import { statusOf } from '@/lib/status'
import type { ReleaseNodeTask } from '../api'
import { useGridView } from './view'
import { counts, nodeName, progressGrid, progressState, taskStatus } from './tasks'
import T from './text.json'
import {
  Checkbox,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  LOADED,
  NameLink,
  SectionTitle,
  Status,
  Time,
} from '@/kit'

const D = msg.release.releases.detailPage
const progressLabels = { ...T.progress, warn: msg.status.release.unconfirmed }
export function NodeProgress({
  nodes,
  active,
  group,
  choose,
}: {
  nodes: ReleaseNodeTask[]
  active?: ReleaseNodeTask
  group: string
  choose: (id: string) => void
}) {
  const view = useGridView(progressGrid(nodes.length), progressLabels)
  const [onlyBad, setOnlyBad] = useState(false)
  const [badFirst, setBadFirst] = useState(false)
  const selected = new Set(active ? [active.id] : [])
  const items = nodes.map((n) => ({
    id: n.id,
    name: nodeName(n),
    state: progressState(taskStatus(n)),
    why: [
      statusOf('release', taskStatus(n)).label,
      n.progress + '%',
      n.message,
      n.releaseBlockedReason,
    ]
      .filter(Boolean)
      .join(' · '),
  }))
  // 再点一次高亮的节点回到全部节点；整行可点，点在节点名按钮上时只由按钮处理，避免切两次。
  const toggle = (id: string) => choose(active?.id === id ? '' : id)
  // 左栏 280：只放节点名和状态两列，单行，两列合计不超过 256 才不横向滚动；状态列放得下“结果待确认”；节点编号悬停看，进度和说明在选中后的节点信息里。
  const cols: Column<ReleaseNodeTask>[] = [
    {
      key: 'name',
      title: D.nodeCols.node,
      width: 128,
      ellipsis: true,
      render: (_, n) => (
        <NameLink pressed={active?.id === n.id} onClick={() => toggle(n.id)}>
          {nodeName(n)}
        </NameLink>
      ),
    },
    {
      key: 'state',
      title: D.nodeCols.status,
      width: 124,
      render: (_, n) => <Status domain="release" value={taskStatus(n)} />,
    },
  ]
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <SectionTitle>
          {D.nodesTitle} · {nodes.length}
        </SectionTitle>
        {view.switcher}
      </div>
      {view.hex ? (
        <>
          <HexLegend
            mode="run"
            counts={counts(items)}
            hidden={view.hidden}
            labels={progressLabels}
            onToggle={view.toggle}
          />
          <div className="flex flex-wrap items-center gap-2">
            <Checkbox checked={onlyBad} onChange={(next) => setOnlyBad(next)}>
              {T.onlyBad}
            </Checkbox>
            <Checkbox checked={badFirst} onChange={(next) => setBadFirst(next)}>
              {T.badFirst}
            </Checkbox>
          </div>
          <HexGrid
            mode="run"
            ariaLabel={T.progressLabel}
            groups={[{ key: 'release', name: group, items }]}
            labels={progressLabels}
            hint={T.show}
            badLabel={T.progress.err}
            onlyBad={onlyBad}
            badFirst={badFirst}
            selected={selected}
            hidden={view.hidden}
            onOpen={(item) => choose(item.id)}
            onSelect={(ids) => choose([...ids].find((id) => id !== active?.id) ?? '')}
          />
        </>
      ) : (
        // 左栏里的表格直接铺到两边，不在栏里再套一个框
        <div className="-mx-4">
          <DataTable
            variant="bare"
            noFoot
            density="compact"
            columns={cols}
            data={nodes}
            query={LOADED}
            rowKey={(n) => n.id}
            current={(n) => n.id === active?.id}
            onRow={(n) => ({
              onClick: (e) => {
                if (!(e.target as HTMLElement).closest('button, a')) toggle(n.id)
              },
            })}
            empty={{ title: msg.common.empty }}
          />
        </div>
      )}
    </div>
  )
}

/** 选中节点后在日志上方列出它的进度、尝试次数和说明；回到整次发布：再点一次高亮的节点，或日志范围下拉选“全部节点”。 */
/** told 是原因已经写在上面的失败提示里，这里不重复。 */
export function TaskFacts({ task, told }: { task: ReleaseNodeTask; told: boolean }) {
  // 节点名已经在左栏高亮、在日志范围里写着，这里不重复；排成一行，把高度留给日志
  const status = taskStatus(task)
  return (
    <DescriptionList
      layout="inline"
      items={[
        { label: D.nodeCols.status, value: <Status domain="release" value={status} /> },
        status === 'running' && { label: D.nodeCols.progress, value: task.progress + '%' },
        { label: D.nodeCols.attempt, value: task.attempt },
        { label: D.nodeCols.updatedAt, value: <Time value={task.updatedAt} /> },
        { label: T.task, value: <CopyText value={task.id} /> },
        !!task.message && !told && { label: D.nodeCols.message, value: task.message },
        !!task.releaseBlockedReason && { label: T.blocked, value: task.releaseBlockedReason },
        !!task.rollbackVersion && { label: T.previous, value: task.rollbackVersion },
      ]}
    />
  )
}
