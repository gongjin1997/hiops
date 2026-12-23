import { Page } from '@/components/common/page'
import { Envs } from './envs'
import { Site } from './site'
import { Users } from './users'

/** 系统设置：现场名称和时区、环境、用户。只有管理员能进 */
export function SettingsPage() {
  return (
    <Page title="系统设置" fill="screen">
      <div className="grid min-h-0 gap-5 lg:grid-cols-[360px_minmax(0,1fr)]">
        <div className="flex min-h-0 flex-col gap-5 lg:overflow-y-auto">
          <Site />
          <Envs />
        </div>
        <Users />
      </div>
    </Page>
  )
}
