import type { ConfigLabelCandidateListResponse } from '@/api/schema'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { Label, Mode } from './model'
import type { useStackSources } from './useStackSources'
import M from './messages.json'
import { Field, Hint, Notice, Radio, RadioGroup, RemoteSelect } from '@/kit'

type State = ReturnType<typeof useStackSources>
type Props = {
  env: string
  state: State
  clearError: () => void
  labelError?: string
}

// 全局配置是单独的来源，不和标签混在一起选。
async function readLabels(env: string, q: string, cursor: string, signal: AbortSignal) {
  const { items, nextCursor } = await api.get<ConfigLabelCandidateListResponse>(
    envApi(env, '/config-center/labels/candidates'),
    { query: { q, limit: 20, cursor }, signal },
  )
  return { items: items.filter((row) => row.id.toLowerCase() !== 'global'), nextCursor }
}
const deniedError = (e: unknown) => isApiError(e) && [401, 403, 404].includes(e.status)

function Labels({ env, state, clearError, labelError }: Props) {
  const { denyLabels } = state
  const selected = new Map(state.labels.map((l) => [l.id, l]))
  return (
    <Field label={M.labels} required error={labelError} help={state.empty ? M.pick : M.labelsHint}>
      <RemoteSelect<Label>
        multiple
        aria-label={M.search}
        placeholder={M.placeholder}
        queryKey={[env, 'apps', 'stack-labels']}
        fetchPage={(q, cursor, signal) => readLabels(env, q, cursor, signal)}
        deniedText={(e) => (deniedError(e) ? M.denied : undefined)}
        texts={{ failed: M.labelError }}
        emptyHint={M.empty}
        labels={Object.fromEntries(state.labels.map((l) => [l.id, l.name]))}
        value={state.labels.map((l) => l.id)}
        onLoad={({ error }) => {
          if (deniedError(error) && state.labels.length) denyLabels()
        }}
        onChange={(ids, items) => {
          const loaded = new Map(items.map((item) => [item.id, item]))
          const rows = ids.map((id) => loaded.get(id) ?? selected.get(id))
          if (rows.every((row): row is Label => !!row)) {
            clearError()
            state.changeLabels(rows.map(({ id, name }) => ({ id, name })))
          }
        }}
      />
    </Field>
  )
}

export function SourceFields(props: Props) {
  const { state, clearError } = props
  if (!state.config && !state.global && !state.enabled) return null
  return (
    <div className="flex flex-col gap-2">
      <Field label={M.heading}>
        <RadioGroup
          aria-label={M.heading}
          value={state.mode}
          onChange={(next) => {
            clearError()
            state.changeMode(next as Mode)
          }}
        >
          <Radio value="template">{M.template}</Radio>
          {state.global && <Radio value="global">{M.global}</Radio>}
          {state.config && <Radio value="labels">{M.labels}</Radio>}
        </RadioGroup>
      </Field>
      {state.mode === 'global' && state.permitted && <Hint>{M.globalHint}</Hint>}
      {state.mode === 'labels' && state.permitted && <Labels {...props} />}
      {state.loading && (
        <span className="text-13 text-muted-foreground" role="status">
          {M.loading}
        </span>
      )}
      {state.error && <Notice type="error">{state.error}</Notice>}
    </div>
  )
}
