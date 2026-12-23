import { useQuery } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import type { ColumnDef } from '@tanstack/react-table'
import { ChevronDown, FolderInput, PackageOpen, PackagePlus, Upload } from 'lucide-react'
import { useMemo, useRef, useState } from 'react'
import { confirm } from '@/components/common/confirm'
import { FacetedFilter } from '@/components/common/faceted-filter'
import { Can } from '@/components/common/misc'
import { Page } from '@/components/common/page'
import { SearchInput } from '@/components/common/search-input'
import { EmptyState, NoResults } from '@/components/common/states'
import { nameClass } from '@/components/common/value'
import { DataTable, RowActions, useLocalPagination } from '@/components/data-table'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useListParams } from '@/hooks/use-list-params'
import { useRefresh } from '@/hooks/use-refresh'
import { act, actOrStay } from '@/lib/act'
import { size, useTime } from '@/lib/time'
import type { Package } from '@/types/api'
import { packageKinds } from '@/types/dict'
import { packageApi, packagesQuery } from './api'
import { ImportDialog } from './import-dialog'
import { PackageSheet } from './package-sheet'
import type { PackageSearch } from './routes'
import { UploadList, useUploads } from './uploads'

/** 安装包库：基础环境和产品都是安装包。上传、看里面写了什么、删除 */
export function PackagesPage() {
  const query = useQuery(packagesQuery())
  const navigate = useNavigate()
  const refresh = useRefresh()
  const time = useTime()
  const uploads = useUploads()
  const picker = useRef<HTMLInputElement>(null)
  const [open, setOpen] = useState<Package | null>(null)
  const [importing, setImporting] = useState(false)
  const { search, setSearch, resetSearch } = useListParams<PackageSearch>()

  const word = (search.keyword ?? '').toLowerCase()
  const shown = query.data?.filter(
    (p) =>
      (!search.kind?.length || search.kind.includes(p.spec.kind)) &&
      [p.name, p.version, p.spec.title, p.spec.description].some((v) =>
        v.toLowerCase().includes(word),
      ),
  )
  const { rows, pagination } = useLocalPagination(shown)

  const addSamples = async () => {
    if (await act(packageApi.addSamples, '示例包已放入安装包库')) await refresh('packages')
  }
  const columns = useMemo<ColumnDef<Package>[]>(() => {
    const remove = (p: Package) =>
      confirm({
        title: `删除 ${p.spec.title} ${p.version}？`,
        description: '库里就没有这个版本了，以后要用得重新上传。',
        danger: true,
        onConfirm: actOrStay(async () => {
          await packageApi.remove(p)
          await refresh('packages')
        }, '已删除'),
      })
    return [
      {
        id: 'title',
        header: '软件',
        meta: { alwaysVisible: true },
        cell: ({ row: { original: p } }) => (
          <button type="button" className={nameClass} onClick={() => setOpen(p)}>
            {p.spec.title}
          </button>
        ),
      },
      { accessorKey: 'version', header: '版本' },
      {
        id: 'kind',
        header: '类型',
        cell: ({ row }) => packageKinds.label(row.original.spec.kind),
      },
      {
        id: 'description',
        header: '说明',
        cell: ({ row: { original: p } }) => (
          <span className="block max-w-[520px] truncate" title={p.spec.description}>
            {p.spec.description || '-'}
          </span>
        ),
      },
      { id: 'size', header: '大小', cell: ({ row }) => size(row.original.size) },
      {
        id: 'at',
        header: '放入时间',
        cell: ({ row: { original: p } }) => (
          <span title={`${p.createdBy} 放入`}>{time(p.createdAt)}</span>
        ),
      },
      {
        id: 'actions',
        header: '操作',
        meta: { sticky: 'right', align: 'right', alwaysVisible: true },
        cell: ({ row: { original: p } }) => (
          <RowActions
            actions={[
              {
                label: '安装',
                perm: 'operate',
                onClick: () =>
                  void navigate({
                    to: '/installs/new',
                    search: { package: p.name, version: p.version },
                  }),
              },
              {
                label: '下载',
                perm: 'operate',
                onClick: () => window.location.assign(packageApi.downloadUrl(p)),
              },
              { label: '删除', perm: 'operate', danger: true, onClick: () => void remove(p) },
            ]}
          />
        ),
      },
    ]
  }, [navigate, refresh, time])

  const upload = (
    <Button onClick={() => picker.current?.click()}>
      <Upload />
      上传安装包
    </Button>
  )
  return (
    <Page title="安装包库" fill="screen">
      <input
        ref={picker}
        type="file"
        multiple
        hidden
        accept=".gz,.tgz,.tar,.zip"
        aria-label="选择安装包"
        onChange={(e) => {
          for (const f of Array.from(e.target.files ?? [])) void uploads.send(f)
          e.target.value = ''
        }}
      />
      <UploadList {...uploads} />
      <DataTable
        fill
        tableId="packages"
        columns={columns}
        data={rows}
        pagination={pagination}
        getRowId={(p) => `${p.name} ${p.version}`}
        loading={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        toolbar={
          <>
            <SearchInput
              value={search.keyword}
              placeholder="搜安装包"
              onSearch={(keyword) => setSearch({ keyword })}
            />
            <FacetedFilter
              title="类型"
              options={packageKinds.options}
              value={search.kind}
              onChange={(kind) => setSearch({ kind })}
            />
          </>
        }
        actions={
          <Can perm="operate">
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="outline">
                  更多
                  <ChevronDown />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => setImporting(true)}>
                  <FolderInput />
                  从服务器目录导入
                </DropdownMenuItem>
                <DropdownMenuItem onSelect={() => void addSamples()}>
                  <PackagePlus />
                  放入示例包
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
            {upload}
          </Can>
        }
        empty={
          query.data?.length ? (
            <NoResults onReset={resetSearch} />
          ) : (
            <EmptyState
              icon={<PackageOpen />}
              title="安装包库是空的"
              description="基础环境（数据库、ES、K8s）和产品都做成安装包：一个 package.yaml，加上脚本和文件，打成 tar.gz 或 zip。照着示例包改最快。"
              action={
                <Can perm="operate">
                  <div className="flex gap-2">
                    <Button variant="outline" onClick={() => void addSamples()}>
                      放入示例包
                    </Button>
                    {upload}
                  </div>
                </Can>
              }
            />
          )
        }
      />
      <PackageSheet pkg={open} onClose={() => setOpen(null)} />
      {importing && <ImportDialog onClose={() => setImporting(false)} />}
    </Page>
  )
}
