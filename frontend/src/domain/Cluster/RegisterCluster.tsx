import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Button, FormDrawer, Loading, Notice } from '@/kit'
import { clusterKey } from '@/lib/env/manifestCluster'
import { ClusterForm } from './ClusterForm'
import { useSettingsAccess, type SettingsAccess } from '@/lib/env/settingsAccess'
import { useClusterQuery } from './access'
import { denied, useClusterAction } from './action'
import L from './messages.json'

export function RegisterCluster({ env }: { env: string }) {
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="link" size="sm" onClick={() => setOpen(true)}>
        {L.register}
      </Button>
      {open && (
        <Registration
          env={env}
          close={() => {
            setOpen(false)
            void client.invalidateQueries({ queryKey: clusterKey(env), exact: true })
          }}
        />
      )}
    </>
  )
}

type Drawer = { title: string; close: () => void }

function Status({ drawer, message }: { drawer: Drawer; message?: string }) {
  return (
    <FormDrawer open title={drawer.title} readOnly onClose={drawer.close} onSubmit={drawer.close}>
      {message ? <Notice type="warning">{message}</Notice> : <Loading />}
    </FormDrawer>
  )
}

// 只有用户打开抽屉才单独复核本环境的授权。管理页和规划页共用同一条保存及回读路径。
function Registration({ env, close }: { env: string; close: () => void }) {
  const { access, loading } = useSettingsAccess(env, 'k8s')
  const drawer = { title: L.title.replace('{env}', access?.name || env), close }
  if (!access?.write) return <Status drawer={drawer} message={loading ? undefined : L.denied} />
  return <CheckSource key={access.key} access={access} drawer={drawer} />
}

function CheckSource({ access, drawer }: { access: SettingsAccess; drawer: Drawer }) {
  const query = useClusterQuery(access)
  const action = useClusterAction(access, query)
  if (action.denied || denied(query.error)) return <Status drawer={drawer} message={L.denied} />
  if (action.uncertain || query.error) return <Status drawer={drawer} message={L.unconfirmed} />
  if (!query.data || !query.isFetchedAfterMount) return <Status drawer={drawer} />
  if (action.conflict || query.data.source !== 'unconfigured')
    return <Status drawer={drawer} message={action.conflict ? L.exists : L.registered} />
  return <ClusterForm data={query.data} action={action} registration={drawer} />
}
