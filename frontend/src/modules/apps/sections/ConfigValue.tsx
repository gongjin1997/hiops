import type { TemplateParam } from '@/api/schema'
import { useState } from 'react'

import { useQuery } from '@tanstack/react-query'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import type { PickerHost } from '@/domain/HostPicker/hosts'
import { usePermissions } from '@/lib/auth'
import { msg } from '@/i18n'
import { scalarParams, type ConfigRow } from '../configUpdates'
import M from '../configMessages.json'
import { Button, FormModal, Hint, Input, Select, Switch, Textarea, useConfirm } from '@/kit'
import { hostListQuery } from '@/lib/query/hosts'

const C = msg.common
type Props = {
  env: string
  row: ConfigRow
  label: string
  params: TemplateParam[]
  change: (value: string) => void
}
type Editor = { close: () => void; apply: (next: string) => void; original: string }
type Property = {
  key: string
  kind: 'string' | 'boolean' | 'number' | 'null' | 'nested'
  value: unknown
}
const fresh = (): Property => ({ key: '', kind: 'string', value: '' })
function parse(text: string) {
  try {
    return JSON.parse(text)
  } catch {
    return undefined
  }
}
function objectRows(original: string): Property[] {
  const source = parse(original)
  if (!source || Array.isArray(source) || typeof source !== 'object') return []
  return Object.entries(source).map(([key, value]) => ({
    key,
    value,
    kind:
      value === null
        ? 'null'
        : typeof value === 'number'
          ? 'number'
          : typeof value === 'boolean'
            ? 'boolean'
            : typeof value === 'string'
              ? 'string'
              : 'nested',
  }))
}

function ObjectEditor({ original, apply, close }: Editor) {
  const [rows, setRows] = useState(() => objectRows(original))
  const [dirty, setDirty] = useState(false)
  const [replace, setReplace] = useState(false)
  const [tried, setTried] = useState(false)
  const valid =
    rows.every(
      (r) =>
        r.key.trim() &&
        (r.kind !== 'number' ||
          (String(r.value).trim() &&
            Number.isFinite(Number(r.value)) &&
            Math.abs(Number(r.value)) <= Number.MAX_SAFE_INTEGER)),
    ) && new Set(rows.map((r) => r.key)).size === rows.length
  const submit = () => {
    if (!valid) {
      setTried(true)
      return
    }
    if (!dirty && original) {
      close()
      return
    }
    if (original && !replace && JSON.stringify(parse(original)) !== original) {
      setReplace(true)
      return
    }
    apply(
      JSON.stringify(
        Object.fromEntries(
          rows.map((r) => [r.key, r.kind === 'number' ? Number(r.value) : r.value]),
        ),
      ),
    )
  }
  const edit = (next: Property[]) => {
    setRows(next)
    setDirty(true)
    setReplace(false)
  }
  return (
    <FormModal
      open
      title={M.objectEdit}
      onClose={close}
      onSubmit={submit}
      submitText={replace ? M.confirmNew : M.apply}
      error={tried && !valid ? M.invalidObject : undefined}
      width={800}
    >
      <div className="flex flex-col gap-2">
        {replace && <Hint>{M.normalize}</Hint>}
        {rows.map((r, i) => {
          const update = (patch: Partial<Property>) =>
            edit(rows.map((v, j) => (i === j ? { ...v, ...patch } : v)))
          return (
            <div
              key={i}
              className="grid grid-cols-[minmax(0,1fr)_7rem_minmax(0,1.4fr)_auto] grid-cols-[repeat(2,minmax(0,1fr))] gap-3"
            >
              <Input
                aria-label={M.property + (i + 1)}
                placeholder={M.property}
                value={r.key}
                onChange={(e) => update({ key: e.target.value })}
              />
              {r.kind === 'nested' ? (
                <Hint>{M.frozen}</Hint>
              ) : (
                <Select
                  aria-label={M.kind + (i + 1)}
                  value={r.kind}
                  options={[
                    { value: 'string', label: M.ordinary },
                    { value: 'number', label: M.number },
                    { value: 'boolean', label: M.boolean },
                    { value: 'null', label: M.emptyVal },
                  ]}
                  onChange={(kind) =>
                    update({
                      kind,
                      value: kind === 'null' ? null : kind === 'boolean' ? false : '',
                    })
                  }
                />
              )}
              {r.kind === 'boolean' ? (
                <Switch
                  aria-label={M.propValue + (i + 1)}
                  checked={r.value === true}
                  onChange={(value) => update({ value })}
                />
              ) : r.kind === 'nested' || r.kind === 'null' ? (
                <span />
              ) : (
                <Input
                  aria-label={M.propValue + (i + 1)}
                  placeholder={M.propValue}
                  value={String(r.value)}
                  onChange={(e) => update({ value: e.target.value })}
                />
              )}
              <Button variant="outline" onClick={() => edit(rows.filter((_, j) => j !== i))}>
                {C.remove}
              </Button>
            </div>
          )
        })}
        <Button variant="outline" onClick={() => edit([...rows, fresh()])}>
          {M.addProp}
        </Button>
      </div>
    </FormModal>
  )
}

function HostEditor({ env, original, apply, close }: Editor & { env: string }) {
  const [ids, setIds] = useState<string[]>(() => {
    const saved = parse(original)
    return Array.isArray(saved) ? saved.map((v) => v?.hostName).filter(Boolean) : []
  })
  const [tried, setTried] = useState(false)
  const hosts = useQuery({
    ...hostListQuery<PickerHost>(env),
    enabled: ids.length > 0,
    retry: false,
  })
  const submit = () => {
    const selected = ids.map((id) => (hosts.data?.items ?? []).filter((h) => h.hostName === id))
    if (
      hosts.isError ||
      hosts.isFetching ||
      !ids.length ||
      selected.some((h) => h.length !== 1 || !h[0].address || h[0].lifecycleStatus === 'retired')
    ) {
      setTried(true)
      return
    }
    apply(JSON.stringify(selected.map(([h]) => ({ hostName: h.hostName, ip: h.address }))))
  }
  return (
    <FormModal
      open
      title={M.hostEdit}
      onSubmit={submit}
      submitText={M.apply}
      onClose={close}
      error={tried ? M.invalidHosts : undefined}
    >
      <HostPicker
        env={env}
        value={ids}
        valueKey="hostName"
        onChange={(v) => {
          setIds(v)
          setTried(false)
        }}
      />
    </FormModal>
  )
}

export function ConfigValue({ env, row, label, params, change }: Props) {
  const [edit, setEdit] = useState(false)
  const confirm = useConfirm()
  const permissions = usePermissions(env)
  const noHosts =
    row.type === 'hosts' && (!!permissions.error || !permissions.has('cmdb.asset:read'))
  const value = String(row.value)
  const options = scalarParams(params)
  const variable = /^\$\{([^{}$]+)\}$/.exec(value)?.[1]
  const close = () => setEdit(false)
  const apply = (next: string) => {
    close()
    if (value !== next) change(next)
  }
  const replace = async (next: string) => {
    if (next === value) return
    if (!value || (await confirm({ title: M.reset, okText: M.confirmNew, warning: true })))
      change(next)
  }
  return (
    <div className="flex flex-col gap-1" data-config-input="">
      {variable ? (
        <div className="flex flex-wrap items-center gap-2">
          <Hint>{options.find((p) => p.key === variable)?.label || variable}</Hint>
          <Button variant="outline" size="sm" onClick={() => void replace('')}>
            {M.manual}
          </Button>
        </div>
      ) : row.type === 'string' ? (
        <Textarea
          aria-label={label}
          autoResize={{ minRows: 1, maxRows: 4 }}
          value={value}
          onChange={(e) => change(e.target.value)}
        />
      ) : noHosts ? (
        <Hint>{M.noHosts}</Hint>
      ) : (
        <Button variant="outline" aria-label={label} onClick={() => setEdit(true)}>
          {row.type === 'hosts' ? M.hostEdit : M.objectEdit}
          {value && ' · ' + M.configured}
        </Button>
      )}
      {!!options.length && (
        <Select
          aria-label={M.variable + ' · ' + label}
          placeholder={M.variable}
          value={null}
          options={options.map((p) => ({ label: p.label || p.key, value: p.key }))}
          onSelect={(key) => void replace('${' + key + '}')}
        />
      )}
      {edit &&
        !noHosts &&
        (row.type === 'hosts' ? (
          <HostEditor env={env} original={value} apply={apply} close={close} />
        ) : (
          <ObjectEditor original={value} apply={apply} close={close} />
        ))}
    </div>
  )
}
