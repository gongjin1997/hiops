import { useQuery } from '@tanstack/react-query'
import { Link, useParams, useSearch } from '@tanstack/react-router'
import { Page } from '@/components/common/page'
import { EmptyState, QueryBoundary } from '@/components/common/states'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { hostsQuery } from '@/modules/hosts/api'
import { packagesQuery } from '@/modules/packages/api'
import { useEnv } from '@/stores/env'
import type { InstallDetail } from '@/types/api'
import { installQuery, installsQuery } from './api'
import { Chooser } from './chooser'
import { Editor } from './editor'

/** 装一套软件：先选软件，再填一页 */
export function NewInstallPage() {
  const search = useSearch({ strict: false }) as {
    package?: string
    version?: string
    like?: string
  }
  const packages = useQuery(packagesQuery())
  const like = useQuery(installQuery(search.like ?? ''))
  const name = search.package
  const title = packages.data?.find((p) => p.name === name)?.spec.title ?? name
  const crumb = name ? `安装${title}` : '安装软件'
  return (
    <Page title={crumb} crumb={crumb} fill="screen">
      {!name ? (
        <QueryBoundary query={packages}>{(all) => <Chooser packages={all} />}</QueryBoundary>
      ) : search.like && !like.data ? (
        <QueryBoundary query={like}>{() => null}</QueryBoundary>
      ) : (
        <Loaded key={name} name={name} wanted={search.version} like={like.data} />
      )}
    </Page>
  )
}

/** 改一套装好的：版本、机器、设置 */
export function ChangeInstallPage() {
  const { id } = useParams({ strict: false }) as { id: string }
  const { version } = useSearch({ strict: false }) as { version?: string }
  const query = useQuery(installQuery(id))
  const crumb = `${version ? '升级' : '改设置'}：${query.data?.name ?? ''}`
  return (
    <Page title={crumb} crumb={crumb} fill="screen">
      <QueryBoundary query={query}>
        {(d) => <Loaded key={id} name={d.package} wanted={version} detail={d} like={d} />}
      </QueryBoundary>
    </Page>
  )
}

function Loaded({
  name,
  ...rest
}: {
  name: string
  wanted?: string
  detail?: InstallDetail
  like?: InstallDetail
}) {
  const env = useEnv()
  const packages = useQuery(packagesQuery())
  const hosts = useQuery(hostsQuery(env))
  const installs = useQuery(installsQuery(env))
  const waiting = [packages, hosts, installs].find((q) => q.data === undefined)
  if (waiting) return <QueryBoundary query={waiting as typeof hosts}>{() => null}</QueryBoundary>
  const versions = packages.data!.filter((p) => p.name === name)
  if (!versions.length)
    return (
      <Card className="flex items-center justify-center">
        <EmptyState
          title="安装包不在库里"
          description={`把 ${name} 的安装包重新上传到安装包库，再回来操作。`}
          action={
            <Button asChild>
              <Link to="/packages">去安装包库</Link>
            </Button>
          }
        />
      </Card>
    )
  return <Editor versions={versions} hosts={hosts.data!} installs={installs.data!} {...rest} />
}
