import { useMemo, type ReactNode } from 'react'
import { Combobox, type ComboOption } from '@/components/common/combobox'
import { NumberInput } from '@/components/common/number-input'
import { PasswordInput } from '@/components/common/password-input'
import { Field, FormGrid } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Select } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { size } from '@/lib/time'
import type { Host, HostRole, InstallDetail, InstallRow, Param, Spec } from '@/types/api'
import { countText, fitsArch, isKept, type Values } from './form-model'

/** 一个角色装到哪些机器上 */
export function HostField({
  role,
  spec,
  hosts,
  locked,
}: {
  role: HostRole
  spec: Spec
  hosts: Host[]
  locked: boolean
}) {
  const options = useMemo<ComboOption[]>(
    () =>
      hosts.map((h) => {
        const fits = fitsArch(spec, h)
        return {
          value: h.id,
          label: h.name,
          disabled: !fits,
          description: [
            h.ip,
            fits ? '' : `${h.facts.arch}，装不了`,
            h.online ? '' : '离线',
            `${h.facts.cpu} 核 ${size(h.facts.memory)}`,
            h.installs.length ? `装着${h.installs.map((i) => i.name).join('、')}` : '',
          ]
            .filter(Boolean)
            .join(' · '),
        }
      }),
    [hosts, spec],
  )
  return (
    <Field<Values, `hosts.${string}`>
      name={`hosts.${role.role}`}
      label={role.title}
      description={
        locked
          ? '这次只换版本。要加机器、去掉机器，等做完再改'
          : [role.help, countText(role)].filter(Boolean).join('。')
      }
    >
      {(f) => (
        <Combobox
          multiple
          value={f.value}
          onChange={f.onChange}
          disabled={locked}
          maxTags={8}
          placeholder="选机器"
          searchPlaceholder="搜主机名、IP"
          emptyText={hosts.length ? '没有找到' : '还没有接入机器'}
          options={options}
        />
      )}
    </Field>
  )
}

/** 一项设置。like 是照着填的那套，editing 表示在改它，不是另装一套 */
export function ParamField({
  param: p,
  like,
  editing,
}: {
  param: Param
  like?: InstallDetail
  editing: boolean
}) {
  const hint =
    p.type === 'password'
      ? isKept(p, like)
        ? editing
          ? '空着就是不改'
          : '空着就用以前的'
        : p.default !== null
          ? '空着就用安装包里的默认密码'
          : p.generate
            ? '空着由平台生成一个'
            : ''
      : p.optional
        ? '可以不填'
        : ''
  return (
    <Field<Values, `params.${string}`>
      name={`params.${p.name}`}
      label={p.title}
      description={p.help || undefined}
      span={p.type === 'textarea' ? 'full' : undefined}
    >
      {(f) => {
        const text = { ...f, value: String(f.value ?? '') }
        switch (p.type) {
          case 'bool':
            return <Switch checked={!!f.value} onCheckedChange={f.onChange} />
          case 'select':
            return (
              <Select
                {...text}
                clearable={p.optional}
                options={(p.options ?? []).map((o) => ({ value: o.value, label: o.title }))}
              />
            )
          case 'number':
          case 'port':
            return (
              <NumberInput
                {...f}
                value={typeof f.value === 'number' ? f.value : null}
                stepper={false}
                placeholder={hint}
                {...(p.type === 'port' ? { min: 1, max: 65535, precision: 0 } : { precision: 6 })}
              />
            )
          case 'textarea':
            return <Textarea {...text} rows={4} placeholder={hint} spellCheck={false} />
          case 'password':
            return <PasswordInput {...text} placeholder={hint} autoComplete="new-password" />
          default:
            return <Input {...text} placeholder={hint} spellCheck={false} />
        }
      }}
    </Field>
  )
}

const byHand = '-' // 选择器不收空值

/** 取自别的安装的一组设置：选了那一套，地址和密码就不用抄；没有就手工填 */
export function SourceField({
  pkg,
  title,
  params,
  installs,
  chosen,
  field,
}: {
  pkg: string
  title: string
  params: Param[]
  installs: InstallRow[]
  chosen: string
  field: (p: Param) => ReactNode
}) {
  return (
    <>
      <Field<Values, `sources.${string}`>
        name={`sources.${pkg}`}
        label={`用哪一套${title}`}
        description={
          chosen
            ? `${params.map((p) => p.title).join('、')} 自动从它那里取，不用填。`
            : installs.length
              ? undefined
              : `这个环境里还没有装${title}。可以先去装，或者在下面填一套现成的。`
        }
      >
        {(f) => (
          <Select
            {...f}
            value={f.value || byHand}
            onChange={(v) => f.onChange(v === byHand ? '' : v)}
            options={[
              ...installs.map((i) => ({
                value: i.id,
                label: `${i.name}（${i.hosts.join('、')}）`,
              })),
              { value: byHand, label: '都不是，我手工填' },
            ]}
          />
        )}
      </Field>
      {!chosen && <FormGrid>{params.map(field)}</FormGrid>}
    </>
  )
}
