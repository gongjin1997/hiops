import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import { ActionMenu, Button, toast } from '@/kit'
import { DatabaseEditor } from './DatabaseEditor'
import { useDatabaseAccess } from './access'
import DB from './databaseMessages.json'
import L from './messages.json'

type Props = { env: string } & (
  { names: string[]; onCreated?: never } | { names?: never; onCreated: (name: string) => void }
)

// 产品按声明名称自动匹配，模板只接收保存后的连接名。两处都不接触连接配置。
export function RegisterConnection({ env, names, onCreated }: Props) {
  const client = useQueryClient()
  const { access, env: current } = useDatabaseAccess(env)
  const [selection, select] = useState<{ actor: string; env: string; name?: string }>()
  if (!access?.write || !current || names?.length === 0) return null
  const open = (name?: string) => select({ env, name, actor: access.actor })
  const close = () => select(undefined)
  return (
    <>
      {!names ? (
        <Button variant="link" size="sm" onClick={() => open()}>
          {DB.add}
        </Button>
      ) : names.length === 1 ? (
        <Button variant="outline" onClick={() => open(names[0])}>
          {L.declared}
        </Button>
      ) : (
        <ActionMenu
          items={names.map((name) => ({ key: name, label: name, onClick: () => open(name) }))}
        >
          <Button variant="outline">{L.declared}</Button>
        </ActionMenu>
      )}
      {selection?.actor === access.actor &&
        selection.env === env &&
        (!names || names.includes(selection.name ?? '')) && (
          <DatabaseEditor
            key={selection.name}
            env={current}
            declaredName={selection.name}
            onClose={close}
            onSaved={({ name }) => {
              close()
              onCreated?.(name)
              void toast.success(DB.saved)
            }}
            onDenied={() => {
              close()
              void client.invalidateQueries({ queryKey: authKeys.navigation(env) })
              void toast.error(DB.denied)
            }}
          />
        )}
    </>
  )
}
