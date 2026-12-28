// 命令执行（页面设计「命令执行」，整页表单模式）：仅允许选用脚本仓库中已登记脚本，支持执行前预检与生产环境二次确认。
// 两栏（D25）：左边选什么脚本、在哪些主机上跑；右边摘要栏写将要执行什么、脚本内容、目标主机在线情况和预检结果。
import { type ComponentRef, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { CodeViewer } from '@/domain/Code/Code'
import { HostPicker, TargetHostList } from '@/domain/HostPicker/HostPicker'
import { useMe, useNavigation } from '@/lib/auth'
import { envHref, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { errorText, useAction } from '@/lib/query/action'
import { precheckOpsScript, type OpsScript, type ScriptPrecheckResult } from '../api'
import { useRegistry } from '../scriptParams/registry'
import { declaration, identity } from '../commandParams/model'
import { ParameterFields } from '../commandParams/ParameterFields'
import { useCommand } from '../commandParams/useCommand'
import type { Scope } from '../commandParams/request'
import L from '../commandParams/messages.json'
import { scriptCodeLanguage } from '../util'
import {
  AsideSection,
  Button,
  ConfirmProvider,
  CopyText,
  DescriptionList,
  Field,
  FormPage,
  Input,
  Notice,
  NumberInput,
  Select,
  useErrorFocus,
} from '@/kit'

const M = msg.ops.commands

export function CommandsPage() {
  const env = useRequiredEnvId()
  const me = useMe()
  const user = me.data?.user
  const nav = useNavigation(env)
  const current = useCurrentEnvironment()
  const app = current.env?.appId
  if (me.isLoading || nav.isLoading || current.loading) return <Notice>{msg.common.loading}</Notice>
  if (
    me.error ||
    nav.error ||
    !user?.id ||
    !app?.trim() ||
    nav.data?.environmentId !== env ||
    !nav.data.permissions.includes('ops.record:read') ||
    !nav.data.permissions.includes('ops.command:execute')
  )
    return <Notice type="warning">{L.denied}</Notice>
  const scope = { env, app, actor: user.id, subject: user.subjectType }
  return (
    <Registry key={JSON.stringify([scope, current.env?.class, current.env?.name])} scope={scope} />
  )
}

function Registry({ scope }: { scope: Scope }) {
  const { env, app, actor } = scope
  const [sp, setSp] = useSearchParams()
  const scriptsQuery = useRegistry(env, app, actor)
  const [name, setName] = useState('')
  const [scriptId, setScriptId] = useState(() => sp.get('scriptId') ?? '')
  const [hosts, setHosts] = useState<string[]>([])
  const [denied, setDenied] = useState(false)
  const [hostIssue, setHostIssue] = useState(false)
  const [timeout, setTimeoutVal] = useState(300)

  // 脚本仓库的预选只在进入时使用，避免切换环境时沿用地址中的同名脚本。
  useEffect(() => {
    if (!sp.has('scriptId')) return
    const rest = new URLSearchParams(sp)
    rest.delete('scriptId')
    setSp(rest, { replace: true })
  }, [sp, setSp])

  const approvedScripts = (scriptsQuery.error ? [] : (scriptsQuery.data ?? [])).filter(
    (sc) => sc.status === 'approved' && !sc.digestMismatch,
  )
  const selectedScript = approvedScripts.find((sc) => sc.id === scriptId)
  const previous = useRef<{ id: string; stamp: string } | null>(null)
  const stamp = identity(selectedScript)
  useLayoutEffect(() => {
    if (previous.current?.id === scriptId && previous.current.stamp !== stamp) setScriptId('')
    previous.current = stamp ? { id: scriptId, stamp } : null
  }, [stamp, scriptId])
  const reload = () => {
    setScriptId('')
    void scriptsQuery.refetch()
  }
  if (denied) return <Notice type="warning">{L.denied}</Notice>
  return (
    <ConfirmProvider key={scriptId}>
      <CommandsForm
        scope={scope}
        scripts={approvedScripts}
        loading={scriptsQuery.isFetching}
        failed={!!scriptsQuery.error}
        reload={reload}
        selectedScript={selectedScript}
        onScript={setScriptId}
        setDenied={setDenied}
        hostIssue={hostIssue}
        setHostIssue={setHostIssue}
        name={name}
        setName={setName}
        hosts={hosts}
        setHosts={setHosts}
        timeout={timeout}
        setTimeoutVal={setTimeoutVal}
      />
    </ConfirmProvider>
  )
}

function CommandsForm({
  scope,
  scripts,
  loading,
  failed,
  reload,
  selectedScript,
  onScript,
  name,
  setName,
  hosts,
  setHosts,
  setDenied,
  hostIssue,
  setHostIssue,
  timeout,
  setTimeoutVal,
}: {
  setDenied: (denied: boolean) => void
  hostIssue: boolean
  setHostIssue: (error: boolean) => void
  scope: Scope
  scripts: OpsScript[]
  loading: boolean
  failed: boolean
  reload: () => void
  selectedScript?: OpsScript
  onScript: (id: string) => void
  name: string
  setName: (name: string) => void
  hosts: string[]
  setHosts: (hosts: string[]) => void
  timeout: number
  setTimeoutVal: (n: number) => void
}) {
  const navigate = useNavigate()
  const { env, app } = scope
  const rules = selectedScript ? declaration(selectedScript, env, app) : { fields: [] }
  const scriptId = selectedScript?.id ?? ''
  const job = useCommand(
    scope,
    rules.error ? undefined : selectedScript,
    rules,
    name,
    hosts,
    timeout,
  )

  /** 点过一次执行以后，没选的脚本和主机才标红 */
  const [tried, setTried] = useState(false)
  const fields = useRef<HTMLDivElement>(null)
  const showErrors = useErrorFocus(fields)
  const hostError = tried && !hosts.length ? M.needHosts : hostIssue ? L.hostsIssue : undefined
  const start = () => {
    if (!selectedScript || !hosts.length) {
      setTried(true)
      showErrors()
    } else void job.start()
  }

  const scriptSelect = useRef<ComponentRef<typeof Select>>(null)
  const hostPicker = useRef<HTMLDivElement>(null)
  const plain = !rules.fields.length
  const issues = plain ? job.problem.fields : undefined
  const scriptIssue = issues?.includes('scriptDigest')
  // 换脚本会重建表单。主机选择仍保留，对应的错误也要等用户改了主机再清掉。
  useLayoutEffect(() => {
    if (!plain) {
      setHostIssue(false)
      return
    }
    if (!issues || job.busy) return
    const invalidHosts = issues.includes('hosts')
    setHostIssue(invalidHosts)
    if (!scriptIssue && !invalidHosts) return
    // 生产确认框退场会把焦点交还给提交按钮，等它关闭后再定位。
    const closing = Array.from(document.querySelectorAll('[role="dialog"]')).find(
      (el) => el.getClientRects().length,
    )
    let frame: number
    function focusIssue() {
      if (closing?.getClientRects().length) {
        frame = requestAnimationFrame(focusIssue)
        return
      }
      if (scriptIssue) scriptSelect.current?.focus()
      else {
        const buttons = hostPicker.current?.querySelectorAll('button') ?? []
        Array.from(buttons)
          .find((b) => b.textContent === msg.assets.hostPicker.change)
          ?.focus()
      }
    }
    focusIssue()
    return () => cancelAnimationFrame(frame)
  }, [plain, issues, job.busy, scriptIssue, setHostIssue])

  // 预检结果写在摘要栏里；脚本或主机一变，旧结果作废
  const [checked, setChecked] = useState<ScriptPrecheckResult | null>(null)
  const precheck = useAction(() => precheckOpsScript(env, { scriptId, targetHosts: hosts }), {
    errorToast: false,
    onSuccess: (res) => setChecked(res),
  })
  const hostsKey = hosts.join(',')
  useEffect(() => {
    setChecked(null)
    precheck.reset()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scriptId, hostsKey])
  useLayoutEffect(() => {
    if (job.problem.denied) setDenied(true)
  }, [job.problem.denied, setDenied])
  const canPrecheck = !!scriptId && !rules.error && !job.problem.reload && hosts.length > 0

  return (
    <FormPage
      fieldsRef={fields}
      actions={
        <>
          <Button variant="outline" onClick={() => navigate(envHref(env, 'ops/runs'))}>
            {msg.common.cancel}
          </Button>
          <Button
            aria-label={M.submit}
            loading={job.busy}
            disabled={job.blocked || failed || loading}
            onClick={start}
          >
            {M.submit}
          </Button>
        </>
      }
      aside={
        <>
          <AsideSection title={M.asideRun}>
            {selectedScript && !rules.error ? (
              <DescriptionList
                columns={2}
                items={[
                  { label: M.script, value: selectedScript.scriptName, span: 'all' },
                  { label: M.scriptType, value: selectedScript.type || 'shell' },
                  { label: M.account, value: job.username || M.defaultAccount },
                  { label: M.timeout, value: M.seconds(timeout) },
                  { label: M.digest, value: <CopyText value={selectedScript.sha256} /> },
                ]}
              />
            ) : (
              <span className="text-13 text-muted-foreground">{M.asideNoScript}</span>
            )}
          </AsideSection>
          {!rules.error && selectedScript?.content && (
            <AsideSection title={M.asideContent}>
              <CodeViewer
                value={selectedScript.content}
                language={scriptCodeLanguage(selectedScript.type)}
                ariaLabel={M.asideContent}
                minHeight={160}
              />
            </AsideSection>
          )}
          <AsideSection title={M.hosts}>
            <TargetHostList env={env} value={hosts} valueKey="hostName" />
          </AsideSection>
          <AsideSection
            title={M.precheck}
            extra={
              <Button
                variant="outline"
                size="sm"
                disabled={job.busy || !canPrecheck}
                loading={precheck.isPending}
                onClick={() => precheck.mutate()}
              >
                {checked ? M.precheckAgain : M.precheckRun}
              </Button>
            }
          >
            {!canPrecheck ? (
              <span className="text-13 text-muted-foreground">{M.precheckNeed}</span>
            ) : precheck.error ? (
              <Notice type="error">{errorText(precheck.error)}</Notice>
            ) : checked ? (
              checked.ready ? (
                <Notice type="success">{M.precheckReady}</Notice>
              ) : (
                <Notice type="warning" title={M.precheckNotReady(checked.reason || '')}>
                  {checked.actionHint}
                  {checked.missingNodes?.length ? (
                    <div>{M.missingNodes(checked.missingNodes.join(msg.common.listSep))}</div>
                  ) : null}
                </Notice>
              )
            ) : (
              <span className="text-13 text-muted-foreground">{M.precheckIdle}</span>
            )}
          </AsideSection>
        </>
      }
    >
      <Field label={M.name}>
        <Input
          aria-label={M.name}
          value={name}
          disabled={job.busy}
          onChange={(e) => setName(e.target.value)}
        />
      </Field>

      <Field
        label={M.script}
        required
        error={tried && !selectedScript ? M.needScript : scriptIssue ? L.scriptIssue : undefined}
        help={
          <>
            {M.intro}{' '}
            <Link
              className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
              to={envHref(env, 'ops/scripts')}
            >
              {M.goScripts}
            </Link>
          </>
        }
      >
        <Select
          ref={scriptSelect}
          aria-label={M.script}
          disabled={plain && job.busy}
          searchable
          placeholder={M.scriptPlaceholder}
          emptyText={M.noScripts}
          loading={loading}
          value={scriptId || undefined}
          onChange={onScript}
          options={scripts.map((sc) => ({
            value: sc.id,
            label: `${sc.scriptName} (${sc.type || 'shell'})`,
          }))}
        />
      </Field>

      {(failed || rules.error || job.problem.reload) && (
        <Notice
          type="error"
          action={
            <Button variant="outline" size="sm" onClick={reload}>
              {L.retry}
            </Button>
          }
        >
          <span>{job.problem.message || rules.error || L.invalid}</span>
        </Notice>
      )}
      {!job.problem.reload &&
        (rules.fields.length ? (
          <ParameterFields
            fields={rules.fields}
            busy={job.busy}
            problem={job.problem}
            values={job.values}
            change={job.change}
          />
        ) : (
          job.problem.message && <Notice type="error">{job.problem.message}</Notice>
        ))}

      <Field
        label={M.hosts}
        required
        error={hostError && <span id="command-hosts-error">{hostError}</span>}
      >
        <div
          ref={hostPicker}
          role="group"
          aria-label={M.hosts}
          aria-invalid={hostError ? true : undefined}
          aria-describedby={hostError ? 'command-hosts-error' : undefined}
        >
          <HostPicker
            env={env}
            value={hosts}
            disabled={job.busy}
            status={hostError ? 'error' : undefined}
            onChange={(next) => {
              setHostIssue(false)
              setHosts(next)
            }}
            valueKey="hostName"
            requireAgent
          />
        </div>
      </Field>

      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field label={M.account}>{job.field}</Field>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field label={M.timeout} required>
            <NumberInput
              disabled={job.busy}
              min={5}
              max={7200}
              value={timeout}
              onChange={(v) => setTimeoutVal(Number(v ?? 300))}
            />
          </Field>
        </div>
      </div>
    </FormPage>
  )
}
