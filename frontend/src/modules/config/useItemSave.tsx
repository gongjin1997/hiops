import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useLocation, useNavigate } from '@/lib/router'
import { useQueryClient, type QueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { authKeys, loginUrl, type Me, type Navigation } from '@/lib/auth'
import { envHref, envKeys, type Environment } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import { configKeys } from './api'
import {
  checkItem,
  trim,
  fieldFeedback,
  readItem,
  writeItem,
  itemBody,
  keyError,
  savedId,
  type Draft,
  type FieldIssue,
} from './itemForm'
import M from './itemFormMessages.json'
import {
  type FormInstance,
  internalError,
  toast,
  useConfirm,
  useOverlayBackground,
  useUnsavedGuard,
} from '@/kit'

export function itemScope(env: string, id: string | undefined, me?: Me, nav?: Navigation) {
  if (
    !me?.user?.id ||
    nav?.environmentId !== env ||
    !Array.isArray(nav.permissions) ||
    !nav.permissions.includes('config.item:write') ||
    (id && !nav.permissions.includes('config.item:read'))
  )
    return
  return JSON.stringify([
    env,
    id,
    me.user.id,
    me.user.subjectType,
    nav.permissions.includes('config.item:read'),
  ])
}

interface Feedback {
  notice?: ReactNode
  fields?: FieldIssue[]
  locked?: boolean
  uncertain?: boolean
}
const uncertain: Feedback = { notice: M.uncertain, locked: true, uncertain: true }
interface Options {
  form: FormInstance<Draft>
  env: string
  id?: string
  scope: string
  original?: Draft
  initial?: Draft
  version?: string | number
  canRead: boolean
}
// 只记录在途范围，不缓存提交参数或敏感值。离开再进入同一对象也不能并发写两次。
const pending = new WeakMap<QueryClient, Set<string>>()

export function useItemSave({
  form,
  env,
  id,
  scope,
  original,
  initial,
  version,
  canRead,
}: Options) {
  const confirm = useConfirm()
  const client = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const [busy, setBusy] = useState(false)
  const [dirty, setDirty] = useState(false)
  const [issue, setIssue] = useState<Feedback>()
  const [conflict, setConflict] = useState(false)
  const [review, setLatest] = useState<{ draft: Draft; version: number | string }>()
  const latest = review?.draft
  const [saved, setSaved] = useState<string>()
  const active = useRef(false)
  const reading = useRef<AbortController | null>(null)
  const baseline = useRef({ initial, version })
  useLayoutEffect(() => {
    if (initial !== baseline.current.initial || version !== baseline.current.version) {
      baseline.current = { initial, version }
      setLatest(undefined)
      setConflict(true)
    }
  }, [initial, version])
  const lock = useRef(false)
  const focus = useRef(false)
  const alert = useRef<HTMLDivElement>(null)
  const confirmation = useRef<Element | null>(null)
  useUnsavedGuard(dirty && !saved)

  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
      reading.current?.abort()
    }
  }, [])
  function current() {
    const actor = client.getQueryState<Me>(authKeys.me)
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      active.current &&
      !actor?.error &&
      !nav?.error &&
      scope === itemScope(env, id, actor?.data, nav?.data)
    )
  }

  // 守卫先随成功状态解除，跳转不使用可能在另一环境触发的计时器。
  // 从列表或详情打开的回到来处（DESIGN.md「弹出层」）；直接打开地址的到详情。只跳一次，重渲染不能再后退一步。
  const from = useOverlayBackground()
  const left = useRef(false)
  useEffect(() => {
    if (!saved || left.current) return
    left.current = true
    if (from) void navigate(-1)
    else
      void navigate(envHref(env, canRead ? 'config/items/' + encodeURIComponent(saved) : 'home'), {
        replace: true,
      })
  }, [saved, env, canRead, navigate, from])

  useLayoutEffect(() => {
    if (!issue || busy || !focus.current) return
    // 弹窗关闭动画结束时会恢复触发点焦点。先让它完成，避免把首错焦点抢走。
    let frame = 0
    function locate() {
      if (!focus.current) return
      if (confirmation.current?.getClientRects().length) {
        frame = requestAnimationFrame(locate)
        return
      }
      confirmation.current = null
      focus.current = false
      const first = issue?.fields?.[0]
      if (first) form.scrollToField(first.name, { focus: true, block: 'center' })
      else alert.current?.focus()
    }
    frame = requestAnimationFrame(locate)
    return () => cancelAnimationFrame(frame)
  }, [issue, busy, form])

  function report(problem: Feedback) {
    if (!current()) return
    if (problem.fields?.length) form.setFields(problem.fields)
    if (problem.locked && !problem.uncertain) form.setFieldValue('secretValue', '')
    focus.current = true
    setIssue(problem)
  }
  function clear(changed?: Partial<Draft>) {
    focus.current = false
    const touched = (name: string) =>
      !changed ||
      Object.hasOwn(changed, name) ||
      (Object.hasOwn(changed, 'sensitive') && (name === 'secretValue' || name === 'value'))
    const reset = (Object.keys(M.fields) as (keyof Draft)[]).filter(
      (name) => touched(name) && form.getFieldError(name).length,
    )
    if (reset.length) form.setFields(reset.map((name) => ({ name, errors: [] })))
    const remaining = issue?.fields?.filter((f) => !touched(f.name))
    setIssue(remaining?.length ? { fields: remaining } : undefined)
  }

  // 人工核对只展示是否设置，不读取明文，也不据此恢复写入或宣告成功。
  async function inspect() {
    if (!issue?.uncertain || !canRead || lock.current || !current()) return
    lock.current = true
    setBusy(true)
    reading.current = new AbortController()
    try {
      const state = await checkItem(
        env,
        id,
        trim(form.getFieldValue('key')),
        trim(form.getFieldValue('labelId')),
        reading.current.signal,
      )
      const result = state
        ? [
            M.latest,
            state.sensitive ? msg.config.items.encrypted : msg.config.items.plain,
            state.hasValue ? msg.config.items.hasValue : msg.config.items.noValue,
            M.checked,
          ].join(' · ')
        : M.ambiguous
      report({
        ...uncertain,
        notice: (
          <>
            {M.uncertain} {result}
          </>
        ),
      })
    } catch (error) {
      if (!current()) return
      if (isApiError(error) && (error.status === 401 || error.status === 403)) {
        report({ notice: M.denied, locked: true })
      } else {
        const failure = internalError(error)
        report({
          ...uncertain,
          notice: (
            <>
              {M.uncertain} {failure?.content ?? failure?.text ?? msg.common.errors.readFailed}
            </>
          ),
        })
      }
    } finally {
      reading.current = null
      lock.current = false
      if (active.current) setBusy(false)
    }
  }

  async function submit(values: Draft) {
    if (!current() || lock.current || issue?.locked || saved) return
    const inFlight = pending.get(client) ?? new Set<string>()
    if (inFlight.has(scope)) {
      report({ notice: M.pending })
      return
    }
    const body = itemBody(values, original)
    const invalid = keyError(values.key)
    if (invalid) {
      report({ fields: [{ name: 'key', errors: [invalid] }] })
      return
    }
    lock.current = true
    setBusy(true)
    clear()
    try {
      if (id && conflict && !latest) {
        reading.current = new AbortController()
        const fresh = await readItem(env, id, reading.current.signal)
        if (
          !current() ||
          initial !== baseline.current.initial ||
          version !== baseline.current.version
        )
          return
        const snapshot = fresh?.draft
        if (!snapshot) {
          report({ notice: fresh ? M.original : M.missing, locked: true })
          return
        }
        setLatest({ draft: snapshot, version: fresh.version })
        report({ notice: M.conflict })
        return
      }

      const source = latest ?? original
      const convert = source && source.sensitive !== body.sensitive
      const replace = source?.sensitive && body.sensitive && body.secretValue !== ''
      if (latest || convert || replace) {
        const action = latest ? M.overwrite : convert ? M.convert : M.replace
        const consequence = convert
          ? body.sensitive
            ? M.toSecret
            : M.toPlain
          : replace
            ? M.replaceBody
            : ''
        const ok = await confirm({
          title: (
            <span
              ref={(el) => {
                if (el) confirmation.current = el.closest('[role="dialog"]')
              }}
            >
              {action + ' · ' + body.key}
            </span>
          ),
          content: (latest ? M.overwriteBody : '') + consequence,
          warning: true,
          okText: action,
        })
        if (!ok || !current()) return
      }
      if (
        !current() ||
        initial !== baseline.current.initial ||
        version !== baseline.current.version
      )
        return
      inFlight.add(scope)
      pending.set(client, inFlight)
      // 不经过 mutation cache，避免保留密码。服务端没有幂等键，不能自动重试。
      const expected = review?.version ?? version
      const result = await writeItem(
        env,
        id,
        body,
        typeof expected === 'number' ? expected : undefined,
      )
      if (!current()) return
      const appId = client
        .getQueryData<Environment[]>(envKeys.list)
        ?.find((row) => row.id === env)?.appId
      const resultId = savedId(result, body, id, appId)
      if (!resultId) {
        report(uncertain)
        return
      }
      void client.invalidateQueries({ queryKey: configKeys.items(env), refetchType: 'none' })
      void toast.success(id ? msg.config.items.saved : msg.config.items.created)
      setSaved(resultId)
    } catch (error) {
      if (!current()) return
      const internal = internalError(error)
      if (internal) report({ notice: internal.content ?? internal.text })
      else if (!isApiError(error)) report(uncertain)
      else if (
        error.code === 'UNEXPECTED_SUCCESS_STATUS' &&
        error.status >= 200 &&
        error.status < 300
      )
        report(uncertain)
      else if (error.status === 422) report(fieldFeedback(error, body.sensitive))
      else if (error.status === 401 || error.status === 403) {
        report({ notice: M.denied, locked: true })
        if (error.status === 401)
          void navigate(loginUrl(location.pathname + location.search), { replace: true })
      } else if (error.status === 404) report({ notice: M.missing, locked: true })
      else if (error.status === 409 && id) {
        setLatest(undefined)
        setConflict(true)
        report({ notice: M.conflict })
      } else if (error.status === 409) report({ notice: M.collision })
      else if (error.status === 400) report({ notice: M.invalid })
      else report(conflict && !latest ? { notice: M.check } : uncertain)
    } finally {
      reading.current = null
      inFlight.delete(scope)
      lock.current = false
      if (active.current) setBusy(false)
    }
  }
  return {
    busy,
    locked: issue?.locked || !!saved,
    inspect: issue?.uncertain && canRead ? inspect : undefined,
    notice: issue?.notice ?? (conflict ? M.conflict : undefined),
    alert,
    latest,
    action: conflict
      ? latest
        ? M.overwrite
        : M.compare
      : id
        ? msg.config.itemForm.save
        : msg.config.itemForm.create,
    hasError: (field: keyof Draft) => issue?.fields?.some((f) => f.name === field),
    change: (changed: Partial<Draft>) => {
      setDirty(true)
      clear(changed)
      if (Object.hasOwn(changed, 'sensitive')) form.setFieldValue('secretValue', '')
    },
    submit,
  }
}
