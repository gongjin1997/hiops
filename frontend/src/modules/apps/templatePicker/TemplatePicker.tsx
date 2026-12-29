// 选部署模板和版本：创建堆栈、运行组成员共用。确认后才替换表单里的选择。
import { useState } from 'react'

import { msg } from '@/i18n'
import type { DeployTemplateListItem } from '@/api/schema'
import { usePagedTemplates } from '../api'
import { VersionSelect } from '../versions/VersionControls'
import { useVersions } from '../versions/requests'
import M from './messages.json'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  Modal,
  Mono,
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
  selected?: { id: string; version?: string }
  close: () => void
  apply: (choice: TemplateChoice) => void
}) {
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [choice, setChoice] = useState<TemplateChoice & { name: string }>()
  const query = usePagedTemplates(env, { page, pageSize, q: q || undefined })
  const versions = useVersions(env, choice?.id)
  const known = versions.data?.items.some((v) => v.version === choice?.version)
  const search = (value: string) => {
    setQ(value.trim())
    setPage(1)
  }
  const pick = ({ id, name, version }: DeployTemplateListItem) =>
    setChoice({ id, name, version: (id === selected?.id && selected.version) || version })
  const columns: Column<DeployTemplateListItem>[] = [
    {
      key: 'name',
      title: T.cols.name,
      ellipsis: true,
      render: (_, t) => <span title={t.name}>{t.name}</span>,
    },
    { key: 'version', title: M.current, width: 128, render: (_, t) => <Mono>{t.version}</Mono> },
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
          aria-pressed={choice?.id === t.id}
          onClick={() => pick(t)}
        >
          {choice?.id === t.id ? M.selected : M.select}
        </Button>
      ),
    },
  ]

  return (
    <Modal
      open
      title={M.choose}
      width={800}
      onClose={close}
      cancelText={msg.common.cancel}
      okText={M.confirm}
      okDisabled={!known || versions.isFetching}
      onOk={() => {
        if (choice) apply({ id: choice.id, version: choice.version })
      }}
    >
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
        {!choice ? (
          <span className="text-13 text-muted-foreground">{M.hint}</span>
        ) : (
          <div className="flex min-h-8 flex-wrap items-center gap-3">
            <span className="min-w-0 flex-[1_1_10rem] truncate font-semibold" title={choice.name}>
              {choice.name}
            </span>
            <VersionSelect
              list={versions}
              version={choice.version}
              label={M.version}
              onChange={(version) => setChoice({ ...choice, version })}
            />
          </div>
        )}
        {versions.error && (
          <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />
        )}
      </div>
    </Modal>
  )
}
