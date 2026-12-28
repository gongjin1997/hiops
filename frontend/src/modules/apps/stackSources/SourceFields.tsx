import { useQuery } from '@tanstack/react-query'
import { configLabelsQuery } from '@/lib/query/config'
import type { Mode } from './model'
import type { useStackSources } from './useStackSources'
import M from './messages.json'
import { Field, Hint, Notice, Radio, RadioGroup, Select } from '@/kit'

type State = ReturnType<typeof useStackSources>
type Props = {
  env: string
  state: State
  clearError: () => void
  labelError?: string
}

function Labels({ env, state, clearError, labelError }: Props) {
  const labels = useQuery(configLabelsQuery(env))
  return (
    <Field
      label={M.labels}
      required
      error={labelError ?? (labels.isError ? M.labelError : undefined)}
      help={state.empty ? M.pick : M.labelsHint}
    >
      <Select<string>
        multiple
        searchable
        aria-label={M.labels}
        placeholder={M.placeholder}
        loading={labels.isLoading}
        options={labels.data?.items.map((l) => ({ value: l.id, label: l.name }))}
        emptyText={M.empty}
        value={state.labels}
        onChange={(ids) => {
          clearError()
          state.changeLabels(ids)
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
