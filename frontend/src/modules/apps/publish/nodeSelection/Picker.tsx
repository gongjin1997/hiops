import { useState } from 'react'

import { msg } from '@/i18n'
import { HexGrid, HexLegend } from '@/domain/Hex/HexGrid'
import type { Artifact } from '../catalog/data'
import { canShowUpgrade, classify, previousOf, toggleSelection, type Option } from './installation'
import { counts, versionGrid } from './tasks'
import { maintenanceNames, MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import { useGridView } from './view'
import T from './text.json'
import { labelOf } from '@/lib/status'
import {
  Button,
  Checkbox,
  type Column,
  CopyText,
  DataTable,
  Digits,
  FilterSelect,
  FormDrawer,
  Hint,
  LOADED,
  SearchInput,
} from '@/kit'
import { MAX_RELEASE_NODES } from '../nodeLimit'

type Props = {
  rows: Option[]
  artifact: Artifact
  application: string
  initial: string[]
  cancel: () => void
  confirm: (ids: string[]) => void
}
const labels = T.versions
/** 图例只列选节点时真能出现的状态；“上一版本”按节点写在各自的行和悬停卡片里，不作为全局状态 */
const LEGEND = ['v1', 'v3', 'idle']
export function NodePicker({ rows, artifact, application, initial, cancel, confirm }: Props) {
  const [selected, setSelected] = useState(() => new Set(initial))
  const [q, setQ] = useState('')
  const [state, setState] = useState<string>()
  const [different, setDifferent] = useState(false)
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(20)
  const [error, setError] = useState('')
  const view = useGridView(versionGrid(rows.length), labels)
  const status = (n: Option) => classify(n, artifact.id)
  const filtered = rows.filter(
    (n) =>
      (!state || status(n) === state) &&
      (!different || canShowUpgrade(status(n))) &&
      [n.name, n.address, n.id].some((v) => v?.toLowerCase().includes(q.trim().toLowerCase())),
  )
  const items = filtered.map((n) => {
    const it = n.installation
    const known = it?.state === 'known' ? it : undefined
    return {
      id: n.id,
      state: status(n),
      name: (n.maintenance ? msg.release.releases.maintenanceLabel(n.name) : n.name) + ' · ' + n.id,
      ip: n.address,
      version: known?.artifactVersion,
      why: known
        ? [
            labels[status(n)],
            known.artifactName,
            known.artifactId,
            known.releaseId,
            ...(previousOf(n) ? [T.previous + ' ' + previousOf(n)] : []),
          ].join(' · ')
        : undefined,
    }
  })
  const totals = counts(items)
  const pageRows = filtered.slice((page - 1) * size, page * size)
  const ids = pageRows.map((r) => r.id)
  const all = !!ids.length && ids.every((id) => selected.has(id))
  const change = (next?: Set<string>) => {
    if (!next || next.size > MAX_RELEASE_NODES) {
      setError(T.limit)
      return
    }
    setError('')
    setSelected(next)
  }
  const toggle = (id: string) => change(toggleSelection(selected, [id], !selected.has(id)))
  // 720 抽屉内容宽约 672px（含纵滚约 656px）：各列总宽控制在 632px 内，避免抽屉内表格横向溢出（DESIGN.md「表格」）
  const columns: Column<Option>[] = [
    {
      key: 'pick',
      selection: true,
      title: (
        <Checkbox
          aria-label={T.all}
          checked={all}
          indeterminate={!all && ids.some((id) => selected.has(id))}
          onChange={(next) => change(toggleSelection(selected, ids, next))}
        />
      ),
      width: 44,
      render: (_, n) => (
        <Checkbox
          aria-label={n.name + ' · ' + n.id}
          checked={selected.has(n.id)}
          onChange={() => toggle(n.id)}
        />
      ),
    },
    {
      key: 'node',
      title: T.name,
      ellipsis: true,
      render: (_, n) => (
        <span title={n.id}>
          {n.maintenance ? msg.release.releases.maintenanceLabel(n.name) : n.name}
        </span>
      ),
    },
    {
      key: 'address',
      title: T.address,
      width: 116,
      ellipsis: true,
      render: (_, n) => <Digits>{n.address}</Digits>,
    },
    {
      key: 'state',
      title: T.status,
      width: 84,
      render: (_, n) => labelOf(labels, status(n), 'release.nodeVersion'),
    },
    {
      key: 'installed',
      title: T.installed,
      width: 140,
      ellipsis: true,
      render: (_, n) =>
        n.installation?.state === 'known' ? (
          <span title={`${n.installation.artifactName} · ${n.installation.artifactVersion}`}>
            <Digits>{n.installation.artifactVersion}</Digits> · {n.installation.artifactName}
          </span>
        ) : (
          msg.common.empty
        ),
    },
    // 上一版本按节点分开标：每台只看它自己的安装记录，不拿别的节点的记录推断（DESIGN.md「蜂窝图」）
    {
      key: 'previous',
      title: T.previous,
      width: 88,
      ellipsis: true,
      render: (_, n) => (previousOf(n) ? <Digits>{previousOf(n)}</Digits> : msg.common.empty),
    },
  ]
  return (
    <FormDrawer
      open
      title={T.choose + ' · ' + application}
      dirty={selected.size !== initial.length || initial.some((id) => !selected.has(id))}
      size={720}
      onClose={cancel}
      submitText={msg.common.ok}
      error={error}
      onSubmit={() => {
        if (
          selected.size < 1 ||
          selected.size > MAX_RELEASE_NODES ||
          [...selected].some((id) => !rows.some((n) => n.id === id))
        ) {
          setError(T.limit)
          return
        }
        confirm([...selected])
      }}
      extraFooter={
        <span className="mr-auto text-muted-foreground">
          {T.selected} {selected.size} / {MAX_RELEASE_NODES} {T.unit}
        </span>
      }
    >
      <div className="flex h-full min-h-0 flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <strong>
              {T.target} · {artifact.name} · {artifact.version}
            </strong>
            <CopyText value={artifact.id} />
          </div>
          {view.switcher}
        </div>
        {rows.some((n) => n.maintenance && selected.has(n.id)) ? (
          <MaintenanceNotice names={maintenanceNames(rows, [...selected])} />
        ) : (
          <Hint>{T.help}</Hint>
        )}
        <div className="flex flex-wrap items-center gap-2">
          <SearchInput
            width={220}
            value={q}
            placeholder={T.find}
            onChange={(v) => {
              setQ(v)
              setPage(1)
            }}
          />
          <FilterSelect
            label={T.status}
            value={state}
            onChange={(v) => {
              setState(v)
              setPage(1)
            }}
            options={(['v1', 'v3', 'idle', 'unknown'] as const).map((value) => ({
              value,
              label: labels[value],
            }))}
          />
          <Checkbox
            checked={different}
            onChange={(next) => {
              setDifferent(next)
              setPage(1)
            }}
          >
            {T.different}
          </Checkbox>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            disabled={!filtered.length}
            onClick={() =>
              change(
                toggleSelection(
                  selected,
                  filtered.map((n) => n.id),
                  true,
                ),
              )
            }
          >
            {T.add}
          </Button>
          <Button variant="outline" disabled={!selected.size} onClick={() => change(new Set())}>
            {T.clear}
          </Button>
          {(q || state || different) && (
            <Button
              variant="link"
              onClick={() => {
                setQ('')
                setState(undefined)
                setDifferent(false)
                setPage(1)
              }}
            >
              {T.reset}
            </Button>
          )}
          <Hint>
            {filtered.length} {T.unit}
          </Hint>
        </div>
        {view.hex && items.length ? (
          <div className="min-h-0 flex-1 overflow-auto">
            <div className="flex flex-col gap-3">
              <HexLegend
                mode="version"
                counts={totals}
                hidden={view.hidden}
                onToggle={view.toggle}
                labels={labels}
                states={LEGEND}
              />
              {!!totals.unknown && (
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    variant="outline"
                    size="sm"
                    aria-pressed={!view.hidden.includes('unknown')}
                    onClick={() => view.toggle('unknown')}
                  >
                    {labels.unknown} {totals.unknown}
                  </Button>
                  <Hint>{T.unverified}</Hint>
                </div>
              )}
              <HexGrid
                mode="version"
                ariaLabel={T.distribution}
                labels={labels}
                selected={selected}
                hidden={view.hidden}
                groups={[
                  {
                    key: 'known',
                    name: application,
                    items: items.filter((it) => it.state !== 'unknown'),
                  },
                  {
                    key: 'unknown',
                    name: labels.unknown,
                    items: items.filter((it) => it.state === 'unknown'),
                  },
                ].filter((g) => g.items.length)}
                onSelect={change}
                onOpen={(n) => toggle(n.id)}
                hint={T.toggle}
              />
            </div>
          </div>
        ) : (
          <DataTable
            variant="inset"
            columns={columns}
            data={pageRows}
            rowKey={(n) => n.id}
            query={LOADED}
            total={filtered.length}
            page={page}
            pageSize={size}
            onPageChange={(p, limit) => {
              setPage(p)
              setSize(limit)
            }}
            empty={{ title: T.noMatch }}
            ariaLabel={T.distribution}
          />
        )}
      </div>
    </FormDrawer>
  )
}
