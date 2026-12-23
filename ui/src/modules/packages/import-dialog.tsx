import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { toast } from 'sonner'
import { confirm } from '@/components/common/confirm'
import { EmptyState, QueryBoundary } from '@/components/common/states'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Table, TableBody, TableCell, TableRow } from '@/components/ui/table'
import { useRefresh } from '@/hooks/use-refresh'
import { actOrStay } from '@/lib/act'
import { errorMessage, isApiError } from '@/lib/http'
import { size, useTime } from '@/lib/time'
import { useAuthStore } from '@/stores/auth'
import { packageApi } from './api'

/** 几个 GB 的包用浏览器传太慢，先用别的办法拷到服务器的目录里，再从这里收进来 */
export function ImportDialog({ onClose }: { onClose: () => void }) {
  const dir = useAuthStore((s) => s.me?.importDir)
  const time = useTime()
  const refresh = useRefresh()
  const [busy, setBusy] = useState('')
  const query = useQuery({
    queryKey: ['incoming'],
    queryFn: ({ signal }) => packageApi.incoming(signal),
    refetchInterval: 3000,
  })
  const take = async (name: string, replace = false) => {
    const p = await packageApi.import(name, replace)
    toast.success(`${p.spec.title} ${p.version} 已放入安装包库`)
    await refresh('packages')
  }
  const start = async (name: string) => {
    setBusy(name)
    try {
      await take(name)
    } catch (e) {
      if (isApiError(e) && e.code === 'exists')
        void confirm({
          title: '替换库里的安装包？',
          description: errorMessage(e),
          confirmText: '替换',
          onConfirm: actOrStay(() => take(name, true)),
        })
      else toast.error(errorMessage(e))
    } finally {
      setBusy('')
    }
  }
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>从服务器目录导入</DialogTitle>
          <DialogDescription>
            包很大时，先把文件拷到平台服务器的{' '}
            <span className="font-mono text-code text-foreground">{dir}</span>，这里就会列出来。
          </DialogDescription>
        </DialogHeader>
        <DialogBody className="pb-5">
          <QueryBoundary
            query={query}
            isEmpty={(files) => !files.length}
            empty={<EmptyState size="sm" title="目录里还没有文件" />}
          >
            {(files) => (
              <div className="overflow-hidden rounded-lg border">
                <Table>
                  <TableBody>
                    {files.map((f) => (
                      <TableRow key={f.name}>
                        <TableCell className="max-w-72 truncate" title={f.name}>
                          {f.name}
                        </TableCell>
                        <TableCell className="tabular-nums text-muted-foreground">
                          {size(f.size)}
                        </TableCell>
                        <TableCell className="tabular-nums text-muted-foreground">
                          {time(f.at)}
                        </TableCell>
                        <TableCell className="text-right">
                          <Button
                            variant="outline"
                            size="sm"
                            loading={busy === f.name}
                            disabled={!!busy && busy !== f.name}
                            onClick={() => void start(f.name)}
                          >
                            导入
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            )}
          </QueryBoundary>
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
