import { failure, readVersions, type Option } from './candidates'
import L from './messages.json'
import { Field, RemoteSelect } from '@/kit'

// 产品版本：按环境检索，候选的值是版本编号，显示“产品 · 版本 · 名称”。
// 检索和翻页只换候选；授权被收回时清掉已选，已选文件与在途核验随之失效。
export function VersionChoice({
  env,
  scope,
  selected,
  change,
}: {
  env: string
  scope: string
  selected?: Option
  change: (option?: Option) => void
}) {
  return (
    <Field label={L.label} required>
      <RemoteSelect
        aria-label={L.label}
        placeholder={L.placeholder}
        clearable={false}
        queryKey={[env, 'apps', 'kit-versions', scope]}
        fetchPage={async (q, cursor, signal) => {
          const { options, next } = await readVersions(env, q, cursor, signal)
          return {
            items: options.map(({ value, label }) => ({ id: value, name: label })),
            nextCursor: next,
          }
        }}
        deniedText={(e) => {
          const reason = failure(e)
          return reason === L.denied || reason === L.query ? reason : undefined
        }}
        texts={{ noMatch: L.noMatch, failed: L.failed, expired: L.cursor, restart: L.restart }}
        emptyHint={L.empty}
        value={selected?.value}
        labels={selected ? { [selected.value]: selected.label } : undefined}
        onChange={(id, item) => {
          if (id && item && id !== selected?.value) change({ value: id, label: item.name ?? id })
        }}
        onLoad={({ error }) => {
          if (error && failure(error) === L.denied && selected) change()
        }}
      />
    </Field>
  )
}
