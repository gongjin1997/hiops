// 巡检（页面设计「巡检」）：选一批主机，看接入状态，还能核对文件。结果只在这个页面里，离开就没有了。
import { useState } from 'react'
import { Download, Play } from 'lucide-react'
import { msg } from '@/i18n'
import { Button, EmptyState, Notice, Panel } from '@/kit'
import { useRequiredEnvId } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { InspectForm } from '../inspection/InspectForm'
import { exportRun, Report } from '../inspection/Report'
import { useInspection } from '../inspection/useInspection'

const I = msg.assets.nodes.inspection

export function InspectionPage() {
  const env = useRequiredEnvId()
  usePageCrumbs([{ label: I.title }])
  return <Inspection key={env} env={env} />
}

function Inspection({ env }: { env: string }) {
  const [choosing, setChoosing] = useState(false)
  const { run, start, recheck, stop } = useInspection(env)
  const begin = (
    <Button onClick={() => setChoosing(true)}>
      <Play aria-hidden />
      {run ? I.again : I.start}
    </Button>
  )
  const done = run?.rows.filter((r) => r.at).length ?? 0
  return (
    <>
      {run ? (
        <Report
          run={run}
          recheck={recheck}
          actions={
            run.busy ? (
              <Button variant="outline" onClick={stop}>
                {I.stop}
              </Button>
            ) : (
              <>
                <Button variant="outline" onClick={() => exportRun(run)}>
                  <Download aria-hidden />
                  {msg.common.export}
                </Button>
                {begin}
              </>
            )
          }
          notice={
            <div className="flex flex-col gap-2" role="status">
              <span className="text-13 text-muted-foreground">
                {I.progress(done, run.rows.length)}
              </span>
              {run.stopped && <Notice type="warning">{I.stopped}</Notice>}
              {run.error && (
                <Notice type="error" title={I.failed}>
                  {run.error}
                </Notice>
              )}
            </div>
          }
        />
      ) : (
        <Panel>
          <EmptyState title={I.empty} description={I.intro} action={begin} />
        </Panel>
      )}
      {choosing && <InspectForm env={env} onClose={() => setChoosing(false)} onStart={start} />}
    </>
  )
}
