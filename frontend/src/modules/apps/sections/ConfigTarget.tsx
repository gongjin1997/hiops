import { useEffect, useState } from 'react'

import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import {
  accessDenied,
  eligible,
  safeLabel,
  typeName,
  problem,
  sameTarget,
  useConfigOptions,
  type ConfigRow,
  type Label,
  type Item,
} from '../configUpdates'
import M from '../configMessages.json'
import { Button, Field, FormModal, Hint, Input, Notice, OptionCards } from '@/kit'

const C = msg.common
type Props = {
  env: string
  scope: string
  old?: ConfigRow
  deny?: (message: string) => void
  onChoose: (item: Item) => void
  close: () => void
}

export function ConfigTarget({ env, scope, old, deny, onChoose, close }: Props) {
  const [label, setLabel] = useState<Label>()
  const [lq, setLq] = useState('')
  const [q, setQ] = useState('')
  const [selected, setSelected] = useState<string>()
  const [tried, setTried] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const labels = useConfigOptions(scope, env, lq)
  const current = labels.isError
    ? undefined
    : labels.data?.pages
        .flatMap((p) => p.items)
        .find((t) => t.id === label?.id && t.name === label?.name && safeLabel(t))
  const items = useConfigOptions(scope, env, q, current?.id ?? '')
  const denied = accessDenied(labels.error)
    ? labels.error
    : accessDenied(items.error)
      ? items.error
      : undefined
  // 候选翻页期间撤权时，不再沿用已打开步骤的上次成功核对。
  useEffect(() => {
    if (deny && denied) {
      close()
      deny(problem(denied))
    }
  }, [close, denied, deny])
  const target = items.isError
    ? undefined
    : (items.data?.pages
        .flatMap((p) => p.items)
        .find((t) => t.id === selected && 'labelId' in t) as Item | undefined)
  const valid =
    current && target && eligible(target, current.id) && target.labelName === current.name
  const changed = old && target && !sameTarget(old, target)
  const busy = labels.isFetching || (!!current && items.isFetching)
  const search = (value: string) => {
    setTried(false)
    setConfirm(false)
    setSelected(undefined)
    setQ(value)
  }
  const options = (isLabel: boolean) => {
    const list = isLabel ? labels : items
    const value = isLabel ? lq : q
    const update = (v: string) => {
      if (isLabel) {
        setLabel(undefined)
        setLq(v)
        search('')
      } else search(v)
    }
    const choices = new Map<string, Label | Item>()
    for (const page of list.data?.pages ?? [])
      for (const entry of page.items) choices.set(entry.id, entry)
    const placeholder = isLabel ? M.queryLabel : M.queryItem
    return (
      <Field label={isLabel ? M.label : M.item} required>
        <Input
          clearable
          aria-label={placeholder}
          placeholder={placeholder}
          maxLength={256}
          value={value}
          onChange={(e) => update(e.target.value)}
        />
        {list.isError ? (
          <Notice
            type="error"
            action={
              <Button variant="link" onClick={() => void list.refetch()}>
                {C.retry}
              </Button>
            }
          >
            {problem(list.error)}
          </Notice>
        ) : list.isLoading ? (
          <Hint>{C.loading}</Hint>
        ) : (
          <div className="flex max-h-[16rem] flex-col gap-1 overflow-auto">
            {!choices.size && (
              <Hint>
                {value ? C.noMatch : isLabel ? M.emptyLabels : M.empty}{' '}
                {value ? (
                  <Button variant="link" onClick={() => update('')}>
                    {M.clearFilter}
                  </Button>
                ) : (
                  <Link target="_blank" rel="noopener" to={envHref(env, 'config/items')}>
                    {M.manage}
                  </Link>
                )}
              </Hint>
            )}
            {!!choices.size && (
              <OptionCards
                columns={1}
                label={isLabel ? M.label : M.item}
                value={isLabel ? current?.id : selected}
                onChange={(id) => {
                  const entry = choices.get(id)
                  if (!entry) return
                  setConfirm(false)
                  setTried(false)
                  if (isLabel) {
                    if (current?.id !== entry.id) {
                      setLabel(entry)
                      search('')
                    }
                  } else setSelected(entry.id)
                }}
                options={[...choices.values()].map((entry) => {
                  const item = !isLabel && 'labelId' in entry ? (entry as Item) : undefined
                  const disabled = isLabel
                    ? !safeLabel(entry)
                    : !item || !eligible(item, current?.id) || item.labelName !== current?.name
                  return {
                    value: entry.id,
                    title: entry.name || C.empty,
                    disabled: disabled || busy,
                    description: disabled
                      ? M.invalidChoice
                      : item && (
                          <>
                            {item.key} · {typeName(item.type)}
                          </>
                        ),
                  }
                })}
              />
            )}
            {list.hasNextPage && (
              <Button
                variant="outline"
                loading={list.isFetchingNextPage}
                onClick={() => void list.fetchNextPage()}
              >
                {M.more}
              </Button>
            )}
          </div>
        )}
      </Field>
    )
  }
  const submit = () => {
    if (busy || labels.isError || items.isError || !target || !valid) {
      setTried(true)
      return
    }
    if (changed && !confirm) {
      setConfirm(true)
      return
    }
    onChoose(target)
  }
  return (
    <FormModal
      open
      width={800}
      title={M.select}
      onClose={close}
      onSubmit={submit}
      submitText={confirm ? M.replace : M.apply}
      error={tried && !valid ? M.noChoice : undefined}
    >
      <div className="flex flex-col gap-4">
        <Hint>{M.unsupported}</Hint>
        <div className="grid grid-cols-[repeat(2,minmax(0,1fr))] gap-3">
          {options(true)}
          {current && !labels.isError ? options(false) : <Hint>{M.noChoice}</Hint>}
        </div>
        {valid && (
          <div className="flex flex-wrap items-center gap-2">
            <span>{current.name}</span>
            <span>{target.name}</span>
            <Hint>
              {target.key} · {typeName(target.type)}
            </Hint>
          </div>
        )}
        {confirm ? <Notice type="warning">{M.clear}</Notice> : old && <Hint>{M.unchanged}</Hint>}
      </div>
    </FormModal>
  )
}
