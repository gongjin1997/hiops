import { useRef, useState } from 'react'
import { toast } from 'sonner'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Progress } from '@/components/ui/misc'
import { useRefresh } from '@/hooks/use-refresh'
import { errorMessage, isApiError } from '@/lib/http'
import { packageApi } from './api'

interface Job {
  id: number
  file: File
  percent: number
  error?: string
  /** 库里已经有这个版本，可以选替换 */
  exists?: boolean
  abort: AbortController
}

/** 正在上传的和没传成的安装包 */
export function useUploads() {
  const refresh = useRefresh()
  const [jobs, setJobs] = useState<Job[]>([])
  const count = useRef(0)
  const change = (id: number, next: Partial<Job>) =>
    setJobs((all) => all.map((j) => (j.id === id ? { ...j, ...next } : j)))
  const drop = (id: number) => setJobs((all) => all.filter((j) => j.id !== id))

  const send = async (file: File, replace = false) => {
    const job: Job = { id: ++count.current, file, percent: 0, abort: new AbortController() }
    setJobs((all) => [...all, job])
    try {
      const p = await packageApi.upload(file, {
        replace,
        signal: job.abort.signal,
        onUploadProgress: (percent) => change(job.id, { percent }),
      })
      drop(job.id)
      toast.success(`${p.spec.title} ${p.version} 已放入安装包库`)
      await refresh('packages')
    } catch (e) {
      if (job.abort.signal.aborted) drop(job.id)
      else
        change(job.id, {
          error: errorMessage(e),
          exists: isApiError(e) && e.code === 'exists',
        })
    }
  }
  return { jobs, send, drop }
}

export function UploadList({ jobs, send, drop }: ReturnType<typeof useUploads>) {
  const sending = jobs.filter((j) => !j.error)
  return (
    <>
      {jobs
        .filter((j) => j.error)
        .map((j) => (
          <Alert
            key={j.id}
            tone="danger"
            title={j.exists ? j.error : `${j.file.name} 不能用`}
            onClose={() => drop(j.id)}
            action={
              j.exists && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => {
                    drop(j.id)
                    void send(j.file, true)
                  }}
                >
                  替换
                </Button>
              )
            }
          >
            {!j.exists && <div className="whitespace-pre-wrap">{j.error}</div>}
          </Alert>
        ))}
      {sending.length > 0 && (
        <Card className="space-y-3 px-5 py-4">
          {sending.map((j) => (
            <div key={j.id} className="flex items-center gap-4 text-sm">
              <span className="w-64 truncate" title={j.file.name}>
                {j.file.name}
              </span>
              <Progress value={j.percent} className="flex-1" />
              <span className="w-16 text-right text-13 tabular-nums text-muted-foreground">
                {j.percent < 100 ? `${Math.floor(j.percent)}%` : '正在检查'}
              </span>
              <Button variant="outline" size="sm" onClick={() => j.abort.abort()}>
                取消
              </Button>
            </div>
          ))}
        </Card>
      )}
    </>
  )
}
