import { useState } from 'react'

import { msg } from '@/i18n'
import { changePageSelection, channels, filterHosts, type Target } from './scope'
import { channelLabel } from './results'
import L from './messages.json'
import {
  Button,
  Checkbox,
  type Column,
  DataTable,
  FilterSelect,
  FormDrawer,
  Hint,
  LOADED,
  Mono,
  SearchInput,
} from '@/kit'

interface Props {
  hosts: Target[]
  value: Set<string>
  onClose: () => void
  onConfirm: (value: Set<string>) => void
}

export function selectColumn<T extends Target>(
  page: T[],
  selected: Set<string>,
  setSelected: (next: Set<string>) => void,
  eligible: (row: T) => boolean = () => true,
): Column<T> {
  const slice = page.filter(eligible)
  const marked = slice.filter((r) => selected.has(r.id))
  return {
    key: 'select',
    selection: true,
    width: 48,
    title: (
      <Checkbox
        aria-label={L.selectAll}
        disabled={!slice.length}
        checked={!!slice.length && marked.length === slice.length}
        indeterminate={!!marked.length && marked.length < slice.length}
        onChange={(next) =>
          setSelected(changePageSelection(selected, slice, next ? slice.map((r) => r.id) : []))
        }
      />
    ),
    render: (_, r) => (
      <Checkbox
        disabled={!eligible(r)}
        aria-label={[L.selectOne, r.id, r.name, r.address].join(' ')}
        checked={selected.has(r.id)}
        onChange={(next) => setSelected(changePageSelection(selected, [r], next ? [r.id] : []))}
      />
    ),
  }
}

// 和主机选择器相同的跨页勾选方式。只使用本次巡检可选列表，不读旧主机缓存。
export function Picker({ hosts, value, onClose, onConfirm }: Props) {
  const [selected, setSelected] = useState(value)
  const [channel, setChannel] = useState<string>()
  const [term, setTerm] = useState('')
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(20)
  const filtered = filterHosts(hosts, term, channel)
  const slice = filtered.slice((page - 1) * size, page * size)
  const cols: Column<Target>[] = [
    selectColumn(slice, selected, setSelected, (r) => !!r.binding && !r.blocked),
    {
      key: 'host',
      title: L.host,
      ellipsis: true,
      render: (_, r) => (
        <div className="flex flex-col gap-0.5">
          <span title={`${r.name} ${r.address} · ${r.id}`}>
            <strong>{r.name}</strong>{' '}
            <Hint>
              <Mono>{r.address}</Mono>
            </Hint>
          </span>
          {r.blocked && <Hint>{r.blocked}</Hint>}
        </div>
      ),
    },
    { key: 'channel', title: L.channelName, render: (_, r) => channelLabel(r) },
    { key: 'minion', title: L.minion, render: (_, r) => r.master?.minion ?? msg.common.empty },
  ]
  return (
    <FormDrawer
      open
      title={L.choose}
      onClose={onClose}
      onSubmit={() => onConfirm(selected)}
      submitText={msg.common.ok}
      extraFooter={
        <div className="flex flex-wrap items-center gap-2">
          <Hint>{msg.common.selected(String(selected.size), L.count)}</Hint>
          {!!selected.size && (
            <Button variant="link" onClick={() => setSelected(new Set())}>
              {msg.common.clearSelection}
            </Button>
          )}
        </div>
      }
    >
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <SearchInput
            placeholder={L.query}
            value={term}
            onChange={(q) => {
              setTerm(q)
              setPage(1)
            }}
          />
          <FilterSelect
            label={L.channelName}
            options={channels(hosts)}
            width={208}
            value={channel}
            onChange={(v) => {
              setChannel(v)
              setPage(1)
            }}
          />
        </div>
        <DataTable<Target>
          variant="inset"
          columns={cols}
          query={LOADED}
          data={slice}
          rowKey={(r) => r.id}
          total={filtered.length}
          page={page}
          pageSize={size}
          ariaLabel={L.choose}
          onPageChange={(n, next) => {
            setPage(n)
            setSize(next)
          }}
          empty={{ title: L.noMatch }}
        />
      </div>
    </FormDrawer>
  )
}
