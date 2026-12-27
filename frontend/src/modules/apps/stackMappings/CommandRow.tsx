import { useState } from 'react'

import { Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import type { StackOpsCommand } from '../api'
import { encode, issue, problem, read, stackFields, type Mapping, type Script } from './model'
import L from './messages.json'
import s from './mapping.module.css'
import {
  Button,
  Field,
  FormDrawer,
  FormGroup,
  Hint,
  IconButton,
  Input,
  Notice,
  NumberInput,
  Select,
  Textarea,
} from '@/kit'

const E = msg.apps.editor.ops
const fields = stackFields.map((value) => ({
  value,
  label: L.fields[value as keyof typeof L.fields] + ' · ' + value,
}))
const sources = [
  { value: 'fixed', label: L.fixed },
  { value: 'field', label: L.field },
]
type Props = {
  /** 第几条命令（从 0 起），组标题“命令 1 · 名称”用 */
  index: number
  command: StackOpsCommand
  scripts: Script[]
  locked: boolean
  unavailable?: string
  /** 刚添加、还没改过的命令：先不显示校验提示（没输入前不报错） */
  fresh?: boolean
  current: () => boolean | undefined
  change: (command: StackOpsCommand) => void
  remove: () => void
}

// 一条运维命令是一组可增删的字段（FormGroup，D46）：标题行右边是删除，参数映射在抽屉里编辑
export function CommandRow({
  index,
  command,
  scripts,
  locked,
  unavailable,
  fresh,
  current,
  change,
  remove,
}: Props) {
  const [edit, setEdit] = useState<{
    previous: StackOpsCommand
    script: Script
    rows: Mapping[]
    added: Mapping[]
    dirty: boolean
    tried?: boolean
  }>()
  const rows = read(command)
  const selected = scripts.find((item) => item.id === command.scriptId)
  const error = locked || unavailable || fresh ? undefined : problem(command, scripts)
  const active =
    !locked &&
    !unavailable &&
    edit?.previous === command &&
    scripts.find((s) => s.id === edit.script.id) === edit.script
      ? edit
      : undefined
  // Only an explicit selection can replace a previously bound account.
  const selectScript = (script: Script): StackOpsCommand => ({
    ...command,
    scriptId: script.id,
    execUser: script.executeUser ?? command.execUser,
  })
  const switchTo = (script: Script) => {
    if (locked || unavailable || !rows || !current()) return
    setEdit({ previous: command, script, rows, added: [], dirty: script.id !== command.scriptId })
  }
  const close = () => setEdit(undefined)
  function confirm() {
    if (!active || !current()) return
    const { script, rows } = active
    const paramMappings = encode(rows, script, command)
    if (!paramMappings) {
      setEdit({ ...active, tried: true })
      return
    }
    const next = {
      ...(command.scriptId === script.id ? command : selectScript(script)),
      paramMappings,
    }
    if (command.scriptId !== script.id) {
      if (command.scriptName !== undefined) next.scriptName = script.name
      if (command.scriptStatus !== undefined) next.scriptStatus = 'approved'
    }
    change(next)
    close()
  }
  return (
    <FormGroup
      title={E.commandTitle(index + 1, command.commandName.trim())}
      extra={
        !locked &&
        !unavailable && (
          <IconButton
            danger
            label={msg.common.remove + E.commandName}
            icon={<Trash2 />}
            onClick={remove}
          />
        )
      }
    >
      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-12 min-w-0 lg:col-span-4">
          <Field label={E.commandName}>
            <Input
              aria-label={E.commandName}
              disabled={locked}
              value={command.commandName}
              onChange={(e) => change({ ...command, commandName: e.target.value })}
            />
          </Field>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-4">
          <Field label={E.script}>
            <Select
              aria-label={E.script}
              disabled={locked || !!unavailable || !rows}
              searchable
              value={command.scriptId || undefined}
              options={scripts.map((sc) => ({ value: sc.id, label: sc.name }))}
              onChange={(id) => {
                const script = scripts.find((sc) => sc.id === id)
                if (!script || !rows || !current() || command.scriptId === id) return
                if (command.scriptId || rows.length) switchTo(script)
                else change(selectScript(script))
              }}
            />
          </Field>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-4">
          <Field label={E.timeout}>
            <NumberInput
              aria-label={E.timeout}
              disabled={locked}
              value={command.timeoutSeconds}
              min={5}
              max={3600}
              onChange={(n) => change({ ...command, timeoutSeconds: Number(n ?? 300) })}
            />
          </Field>
        </div>
      </div>
      {selected?.executeUser &&
        !locked &&
        !unavailable &&
        rows &&
        command.execUser !== selected.executeUser && (
          <Button
            variant="link"
            onClick={() => {
              if (current()) change(selectScript(selected))
            }}
          >
            {L.bindUser.replace('{user}', selected.executeUser)}
          </Button>
        )}
      <Field label={L.title}>
        <div className="flex flex-wrap items-center gap-2">
          <span>{rows?.length ? rows.map((r) => r.key).join(', ') : L.none}</span>
          {!locked && selected && rows && (
            <Button variant="outline" disabled={!!unavailable} onClick={() => switchTo(selected)}>
              {L.open}
            </Button>
          )}
        </div>
      </Field>
      {error && <Notice type="warning">{error}</Notice>}
      {active && (
        <FormDrawer
          open
          dirty={active.dirty}
          title={L.title}
          onClose={close}
          onSubmit={confirm}
          submitText={L.apply}
        >
          <div className="flex flex-col gap-3">
            <strong>{active.script.name}</strong>
            {active.script.id !== command.scriptId && <Notice>{L.changed}</Notice>}
            {active.rows.some((r) => r.source === 'legacy') && <Notice>{L.keep}</Notice>}
            {!active.script.keys.length && <Hint>{L.empty}</Hint>}
            <MappingRows
              script={active.script}
              rows={active.rows}
              command={command}
              quiet={(row) => !active.tried && active.added.includes(row)}
              change={(next, added) =>
                setEdit({
                  ...active,
                  dirty: true,
                  rows: next,
                  added: added ? [...active.added, added] : active.added,
                })
              }
            />
          </div>
        </FormDrawer>
      )}
    </FormGroup>
  )
}

function MappingRows({
  script,
  rows,
  command,
  quiet,
  change,
}: {
  script: Script
  rows: Mapping[]
  command: StackOpsCommand
  /** 刚添加、还没改过的映射行先不报错，点“确认映射”后再显示 */
  quiet: (row: Mapping) => boolean
  change: (next: Mapping[], added?: Mapping) => void
}) {
  const names = (i: number) =>
    script.keys.filter((k) => !rows.some((r, j) => j !== i && k === r.key))
  return (
    <>
      {rows.map((r, i) => {
        const patch = (value: Partial<Mapping>) =>
          change(rows.map((v, j) => (i === j ? { ...v, ...value } : v)))
        const problem = quiet(r) ? undefined : issue(r, i, rows, script, command)
        const legacy = r.source === 'legacy'
        return (
          <div className="flex flex-col gap-1" key={i}>
            <div className={s.line}>
              <Field label={L.key}>
                <Select
                  aria-label={L.key + ' ' + (i + 1)}
                  searchable
                  disabled={legacy}
                  value={r.key || undefined}
                  placeholder={L.pick}
                  onChange={(key) => patch({ key })}
                  options={names(i).map((value) => ({ value, label: value }))}
                />
              </Field>
              <Field label={L.source}>
                <Select
                  aria-label={L.source + ' ' + (i + 1)}
                  value={r.source}
                  disabled={legacy}
                  options={legacy ? [{ value: 'legacy', label: L.legacy }] : sources}
                  onChange={(source) => patch({ source: source as Mapping['source'], value: '' })}
                />
              </Field>
              <Field label={L.value}>
                {r.source === 'field' ? (
                  <Select
                    aria-label={L.field + ' ' + (i + 1)}
                    options={fields}
                    value={r.value || undefined}
                    onChange={(value) => patch({ value })}
                  />
                ) : (
                  <Textarea
                    aria-label={L.value + ' ' + (i + 1)}
                    autoResize={{ minRows: 1, maxRows: 5 }}
                    readOnly={legacy}
                    value={r.value}
                    onChange={(e) => patch({ value: e.target.value })}
                  />
                )}
              </Field>
              <Button
                variant="ghost"
                size="icon-sm"
                className="text-destructive hover:text-destructive"
                aria-label={L.remove + ' ' + (i + 1)}
                onClick={() => change(rows.filter((_, j) => j !== i))}
              >
                <Trash2 />
              </Button>
            </div>
            {problem && (
              <div className="text-destructive" role="alert">
                {problem}
              </div>
            )}
          </div>
        )
      })}
      {rows.length > 64 && <Notice type="error">{L.limit}</Notice>}
      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="outline"
          disabled={rows.length >= 64 || !names(-1).length || rows.some((r) => !r.key)}
          onClick={() => {
            const added: Mapping = { key: '', source: 'fixed', value: '' }
            change([...rows, added], added)
          }}
        >
          {L.add}
        </Button>
      </div>
    </>
  )
}
