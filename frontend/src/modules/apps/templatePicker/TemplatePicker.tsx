// 选部署模板：创建堆栈、运行组成员共用。点“选择”就用它的当前版本，换版本在表单里的版本下拉。
import { useState } from 'react'

import { msg } from '@/i18n'
import type { DeployTemplateListItem } from '@/api/schema'
import { usePagedTemplates } from '../api'
import M from './messages.json'
import {
  Button,
  type Column,
  DataTable,
  Digits,
  Modal,
  RefreshButton,
  SearchInput,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.apps.templates

export type TemplateChoice = { id: string; version: string }

export function TemplatePicker({
  env,
  selected,
  close,
  apply,
}: {
  env: string
  selected?: { id: string }
  close: () => void
  apply: (choice: TemplateChoice) => void
}) {
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const query = usePagedTemplates(env, { page, pageSize, q: q || undefined })
  const search = (value: string) => {
    setQ(value.trim())
    setPage(1)
  }
  const columns: Column<DeployTemplateListItem>[] = [
    {
      key: 'name',
      title: T.cols.name,
      ellipsis: true,
      render: (_, t) => <span title={t.name}>{t.name}</span>,
    },
    {
      key: 'version',
      title: M.current,
      width: 128,
      render: (_, t) => <Digits>{t.version}</Digits>,
    },
    {
      key: 'steps',
      title: T.cols.steps,
      width: 82,
      align: 'right',
      render: (_, t) => t.stepCount,
    },
    {
      key: 'time',
      title: T.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, t) => <Time value={t.updatedAt} />,
    },
    {
      key: 'ops',
      title: T.cols.actions,
      width: 88,
      render: (_, t) => (
        <Button
          variant="outline"
          size="sm"
          disabled={t.id === selected?.id}
          aria-label={M.select + ' ' + t.name}
          onClick={() => apply({ id: t.id, version: t.version })}
        >
          {t.id === selected?.id ? M.selected : M.select}
        </Button>
      ),
    },
  ]

  return (
    <Modal open title={M.choose} width={800} onClose={close} footer={null}>
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <SearchInput value={q} onChange={search} placeholder={M.search} />
          <RefreshButton refreshing={query.isFetching} onRefresh={() => void query.refetch()} />
        </div>
        <div className="flex h-[clamp(13rem,42vh,28rem)] min-h-0 flex-col">
          <DataTable
            variant="inset"
            density="compact"
            columns={columns}
            rowKey={(t) => t.id}
            query={query}
            data={query.data?.items}
            page={page}
            pageSize={pageSize}
            total={query.data?.total}
            onPageChange={(next, size) => {
              setPage(next)
              setPageSize(size)
            }}
            empty={{ title: T.empty }}
            noMatch={!!q && { title: T.noMatch, onClear: () => search('') }}
          />
        </div>
      </div>
    </Modal>
  )
}
