// 文件分发（页面设计「文件分发」，整页表单模式）：向在线主机分发本地文件、手写文本或仓库文件，经统一执行内核推进并跳至执行详情。
// 两栏（D25）：左边填写，右边摘要栏写将要写到哪里、权限和属主、内容大小、目标主机在线情况。
import { useMemo, useRef, useState } from 'react'
import { useNavigate } from '@/lib/router'

import { FolderOpen, Upload } from 'lucide-react'
import { msg } from '@/i18n'
import { HostPicker, TargetHostList } from '@/domain/HostPicker/HostPicker'
import { useMe } from '@/lib/auth'
import { FilePicker, FileSummary } from '../repositoryDispatch/FilePicker'
import { useRepositoryScope } from '../repositoryDispatch/repository'
import { useRepository } from '../repositoryDispatch/useRepository'
import L from '../repositoryDispatch/messages.json'
import { formatNumber } from '@/lib/format'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useAccountJob } from '../JobAccount'
import Transfer from '@/lib/transfer/messages.json'
import { isValidAbsolutePath, parseOctalMode } from '../util'
import {
  AsideSection,
  Button,
  Checkbox,
  ConfirmProvider,
  DescriptionList,
  Digits,
  Field,
  FileButton,
  FormPage,
  Input,
  Mono,
  Notice,
  Select,
  Textarea,
  useErrorFocus,
} from '@/kit'

const D = msg.ops.dispatch

export function DispatchPage() {
  const env = useRequiredEnvId()
  const user = useMe().data?.user.id
  const scope = useRepositoryScope(env)
  return (
    <ConfirmProvider key={JSON.stringify([user, env, scope])}>
      <DispatchForm env={env} scope={scope} />
    </ConfirmProvider>
  )
}

function DispatchForm({ env, scope }: { env: string; scope?: string }) {
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()

  const [name, setName] = useState('')
  const [hosts, setHosts] = useState<string[]>([])
  const [path, setPath] = useState('')
  const [group, setGroup] = useState('')
  const [mode, setMode] = useState('0644')
  const [backup, setBackup] = useState(false)
  const [content, setContent] = useState('')

  const repo = useRepository(env, scope)
  const { file, issues, clear } = repo
  const hidden = issues.source === L.denied
  const [local, setLocal] = useState<File>()
  const selected = file || local
  const label = file ? L.source : local ? L.local : D.content
  /** 点过一次“发起分发”以后，没填好的栏位才标红 */
  const [tried, setTried] = useState(false)
  const fields = useRef<HTMLDivElement>(null)
  const showErrors = useErrorFocus(fields)
  const { draft, lineCount } = useMemo(() => {
    let lines = content ? 1 : 0
    for (let i = 0; i < content.length; i++) if (content[i] === '\n') lines++
    return { draft: new File([content], 'content.txt', { type: 'text/plain' }), lineCount: lines }
  }, [content])
  const contentError = !selected && content.includes('\0') ? L.content : undefined
  const hostError = tried && !hosts.length ? D.needHosts : issues.hosts
  const pathError = tried && !isValidAbsolutePath(path) ? D.needPath : issues.path
  const job = useAccountJob(env, {
    dirty:
      !!name ||
      !!hosts.length ||
      !!path ||
      !!group ||
      mode !== '0644' ||
      backup ||
      !!content ||
      !!selected,
    success: D.submitted,
    send: (signal, executeUser, confirmEnvironment) => {
      const target = {
        name: name.trim() || undefined,
        hosts,
        path: path.trim(),
        executeUser,
        group: group.trim() || undefined,
        mode: parseOctalMode(mode),
        backup: backup || undefined,
        confirmEnvironment,
      }
      return repo.send(signal, target, local ?? draft)
    },
  })

  const pickLocal = (next?: File) => {
    if (job.busy || repo.open || !next) return
    setLocal(next)
    repo.choose()
  }
  const editText = () => {
    setLocal(undefined)
    repo.choose()
  }

  const handleSubmit = async () => {
    if (repo.open || issues.source || !scope) return
    setTried(true)
    if (!hosts.length || !isValidAbsolutePath(path) || contentError) {
      showErrors()
      return
    }
    await job.start(
      {
        title: prod.isProd ? D.prodConfirmTitle(path.trim()) : D.confirmTitle(path.trim()),
        content: (
          <div className="flex flex-col gap-2">
            {file && <FileSummary file={file} />}
            <DescriptionList
              columns={1}
              items={[
                ...(local
                  ? [
                      {
                        label: L.local,
                        value: local.name + ' · ' + formatNumber(local.size) + ' ' + L.bytes,
                      },
                    ]
                  : []),
                { label: D.owner, value: job.username || D.defaultAccount },
                { label: D.group, value: group.trim() || D.defaultGroup },
              ]}
            />
            {backup ? D.backupNote : D.overwriteNote}
          </div>
        ),
        okText: D.submit,
        warning: true,
        ...prod.confirmProps,
      },
      prod.confirmEnvironment,
    )
  }

  return (
    <FormPage
      fieldsRef={fields}
      actions={
        <>
          {repo.progress ? (
            <Button variant="outline" onClick={repo.pause}>
              {Transfer.cancel}
            </Button>
          ) : (
            <Button variant="outline" onClick={() => navigate(envHref(env, 'ops/runs'))}>
              {msg.common.cancel}
            </Button>
          )}
          <Button
            aria-label={D.submit}
            loading={job.busy}
            disabled={job.blocked || !scope || !!issues.source || repo.open}
            onClick={() => void handleSubmit()}
          >
            {repo.progress
              ? Transfer[repo.progress.phase] + ' ' + repo.progress.percent + '%'
              : D.submit}
          </Button>
        </>
      }
      aside={
        <>
          <AsideSection title={D.asideRun}>
            <DescriptionList
              columns={2}
              items={[
                {
                  label: D.path,
                  value: path.trim() ? <Mono>{path.trim()}</Mono> : D.asideNoPath,
                  span: 'all',
                },
                { label: D.mode, value: <Digits>{mode}</Digits> },
                { label: D.owner, value: job.username || D.defaultAccount },
                { label: D.group, value: group.trim() || D.defaultGroup },
                ...(selected && !hidden
                  ? [{ label, value: selected.name, span: 'all' as const }]
                  : []),
                ...(!hidden
                  ? [
                      {
                        label: D.size,
                        value: file
                          ? formatNumber(file.sizeBytes) + ' ' + L.bytes
                          : local
                            ? formatNumber(local.size) + ' ' + L.bytes
                            : content
                              ? D.sizeValue(lineCount, draft.size)
                              : D.emptyContent,
                      },
                    ]
                  : []),
              ]}
            />
            <span className="text-13 text-muted-foreground">
              {backup ? D.backupNote : D.overwriteNote}
            </span>
          </AsideSection>
          <AsideSection title={D.hosts}>
            <TargetHostList env={env} value={hosts} valueKey="hostName" />
          </AsideSection>
        </>
      }
    >
      <div className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="flex items-center gap-1 text-13 font-medium">
            {label}
            <span aria-hidden className="text-destructive">
              *
            </span>
          </span>
          <div className="flex flex-wrap items-center gap-2">
            {selected && (
              <Button variant="outline" size="sm" disabled={job.busy} onClick={editText}>
                {L.back}
              </Button>
            )}
            <FileButton
              size="sm"
              disabled={job.busy}
              icon={<Upload aria-hidden />}
              onPick={pickLocal}
            >
              {local ? L.replaceLocal : D.loadFile}
            </FileButton>
            {scope && (
              <Button
                variant="outline"
                size="sm"
                disabled={job.busy}
                onClick={() => repo.setOpen(true)}
              >
                <FolderOpen aria-hidden />
                {file ? L.replace : L.open}
              </Button>
            )}
          </div>
        </div>
        {selected ? (
          <>
            {!hidden && file && <FileSummary file={file} />}
            {!hidden && local && (
              <DescriptionList
                columns={1}
                items={[
                  { label: L.local, value: local.name },
                  { label: D.size, value: formatNumber(local.size) + ' ' + L.bytes },
                ]}
              />
            )}
            {!hidden && content && <span className="text-13 text-muted-foreground">{L.draft}</span>}
            {!hidden && local && (
              <span className="text-13 text-muted-foreground">{Transfer.resume}</span>
            )}
          </>
        ) : (
          <Textarea
            aria-label={D.content}
            aria-invalid={(tried && !!contentError) || undefined}
            disabled={job.busy}
            rows={10}
            value={content}
            onChange={(e) => {
              setContent(e.target.value)
              clear()
            }}
            className="font-mono text-13"
          />
        )}
        {tried && contentError && <Notice type="error">{contentError}</Notice>}
        {(issues.source || issues.form) && (
          <Notice type="error">{issues.source || issues.form}</Notice>
        )}
        {repo.open && scope && (
          <FilePicker
            env={env}
            scope={scope}
            apply={(candidate) => {
              repo.choose(candidate)
              setLocal(undefined)
            }}
            denied={repo.denied}
            close={() => repo.setOpen(false)}
          />
        )}
      </div>

      <Field label={D.hosts} required error={hostError}>
        <HostPicker
          env={env}
          disabled={job.busy}
          value={hosts}
          status={hostError ? 'error' : undefined}
          onChange={(v) => {
            setHosts(v)
            clear('hosts')
          }}
          valueKey="hostName"
          requireAgent
        />
      </Field>

      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field label={D.path} required error={pathError} help={D.pathHelp}>
            <Input
              aria-label={D.path}
              disabled={job.busy}
              value={path}
              onChange={(e) => {
                setPath(e.target.value)
                clear('path')
              }}
              placeholder="/etc/app/config.ini"
            />
          </Field>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field label={D.mode} required error={issues.mode}>
            <Select
              aria-label={D.mode}
              disabled={job.busy}
              className="w-[9rem]"
              value={mode}
              onChange={(v) => {
                setMode(v)
                clear('mode')
              }}
              options={['0644', '0600', '0755', '0750'].map((m) => ({ value: m, label: m }))}
            />
          </Field>
        </div>
      </div>

      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field
            label={D.account}
            error={job.username ? undefined : issues.executeUser}
            help={msg.ops.accountChoice.owner}
          >
            {job.field}
          </Field>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field label={D.group} error={issues.group}>
            <Input
              aria-label={D.group}
              disabled={job.busy}
              value={group}
              onChange={(e) => {
                setGroup(e.target.value)
                clear('group')
              }}
            />
          </Field>
        </div>
      </div>

      <Checkbox disabled={job.busy} checked={backup} onChange={setBackup}>
        {D.backup}
      </Checkbox>

      <Field label={D.name}>
        <Input
          aria-label={D.name}
          disabled={job.busy}
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
      </Field>
    </FormPage>
  )
}
