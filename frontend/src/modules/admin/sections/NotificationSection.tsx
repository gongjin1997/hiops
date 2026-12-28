import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from '@/lib/router'
import { hueOf } from '@/lib/kind'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useMe } from '@/lib/auth'
import { adminKeys } from '../api'
import F from '../notificationMessages.json'
import { notify as N } from '../integrationMessages.json'
import {
  availableKinds,
  canTest,
  notifications,
  testSummary,
  type Channel,
  type ChannelList,
  type TestResult,
} from '../notifications'
import type { NotificationModel } from '../useNotificationChannels'
import { ChannelDetails, NotificationDrawer, purposeText } from './NotificationDrawer'
import {
  Button,
  type Column,
  ConfirmProvider,
  CopyText,
  DataTable,
  DescriptionList,
  FormDrawer,
  LOADED,
  NameLink,
  Notice,
  RowActions,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
} from '@/kit'

const C = msg.admin.common

function testLabel(item: Channel, result: TestResult | undefined | null, pending: boolean) {
  if (!item.enabled) return <StatusDot tone="neutral">{C.disabled}</StatusDot>
  if (result?.retry === 'scheduled') return <StatusDot tone="warning">{F.scheduled}</StatusDot>
  if (pending) return <StatusDot tone="warning">{N.pending}</StatusDot>
  if (!result) return <StatusDot tone="neutral">{N.untested}</StatusDot>
  if (result.status === 'failed') return <StatusDot tone="error">{N.failed}</StatusDot>
  if (result.status === 'succeeded') return <StatusDot tone="success">{N.received}</StatusDot>
  return <StatusDot tone="warning">{N.pending}</StatusDot>
}

interface Props {
  model: NotificationModel
  list: ChannelList
  statusError: boolean
}

export function NotificationSection(props: Props) {
  const me = useMe()
  const user = me.data?.user
  if (!user || me.error || props.model.denied) return null
  return (
    <ConfirmProvider key={JSON.stringify([user.id, props.model.write])}>
      <ChannelSection {...props} userId={user.id} />
    </ConfirmProvider>
  )
}

function ChannelSection({ model, list, statusError, userId }: Props & { userId: string }) {
  const { write, attempt, refreshing } = model
  const kinds = availableKinds(list)
  const address = useQuery({
    queryKey: [...adminKeys.settingsAll, 'notification-links', userId],
    queryFn: ({ signal }) => notifications.linkState(signal),
    staleTime: 0,
    gcTime: 0,
    retry: false,
  })
  const [editor, setEditor] = useState<Channel | 'new'>()
  const [view, setView] = useState<string>()
  const [saved, setSaved] = useState<string>()
  const row = useRef<HTMLSpanElement>(null)
  const confirm = useConfirm()
  const returnFocus = useRef<HTMLElement | null>(null)

  useEffect(() => {
    if (!editor && !view) {
      const target = saved ? row.current?.closest('button') : returnFocus.current
      target?.focus()
      returnFocus.current = null
    }
  }, [editor, view, saved])

  const show = (item?: Channel, details = false) => {
    returnFocus.current = document.activeElement as HTMLElement
    setSaved(undefined)
    if (write && !details && (!item || kinds.includes(item.kind))) setEditor(item ?? 'new')
    else setView(item?.id)
  }
  const send = async (item: Channel) => {
    const ok = await confirm({
      title: N.send + msg.common.titleSep + item.name,
      okText: N.send,
      content: (
        <div className="flex flex-col gap-4">
          <span>{N.sendHint}</span>
          <DescriptionList
            columns={1}
            items={[
              { label: N.kind, value: F.kinds[item.kind] },
              { label: N.host, value: item.urlHost },
            ]}
          />
        </div>
      ),
    })
    if (ok) await model.test(item)
  }
  const add = write && (
    <Button onClick={() => show()}>
      <Plus aria-hidden />
      {N.add}
    </Button>
  )
  const attemptFor = (c: Channel) => (attempt?.channel.id === c.id ? attempt : undefined)
  const resultOf = (c: Channel) => {
    const local = attemptFor(c)
    return local ? local.result : c.lastTest
  }
  const columns: Column<Channel>[] = [
    {
      key: 'name',
      title: N.name,
      render: (_, c) => (
        <NameLink onClick={() => show(c, true)}>
          <span ref={saved === c.id ? row : undefined} title={c.name}>
            {c.name}
          </span>
        </NameLink>
      ),
    },
    {
      key: 'kind',
      title: N.kind,
      width: 136,
      render: (_, c) => <Tag hue={hueOf('channel', c.kind)}>{F.kinds[c.kind]}</Tag>,
    },
    { key: 'purposes', width: 112, title: N.purposes, render: (_, c) => purposeText(c.purposes) },
    {
      key: 'status',
      width: 152,
      title: N.test,
      render: (_, c) => {
        const local = attemptFor(c)
        return testLabel(c, resultOf(c), !!local && (local.busy || !!local.message))
      },
    },
    {
      key: 'time',
      showFrom: 1080,
      width: TIME_WIDTH,
      title: C.lastTestedAt,
      render: (_, c) => {
        const result = resultOf(c)
        return <Time value={result?.finishedAt ?? result?.createdAt} />
      },
    },
    {
      key: 'ops',
      width: write ? 150 : 76,
      title: C.actions,
      render: (_, c) => {
        const editable = write && kinds.includes(c.kind)
        const result = resultOf(c)
        const local = attemptFor(c)
        const reread =
          local?.testId && !local.result
            ? local.testId
            : result && (result.status === 'pending' || result.status === 'unknown')
              ? result.testId
              : undefined
        return (
          <RowActions
            actions={[
              { key: 'edit', label: editable ? C.edit : msg.common.view, onClick: () => show(c) },
              editable && {
                key: 'send',
                label: reread
                  ? N.readResult
                  : result?.status === 'failed' || local?.message
                    ? N.retryTest
                    : N.send,
                disabled: !!attempt?.busy || !canTest(c),
                disabledReason: attempt?.busy ? N.testing : N.incomplete,
                onClick: () => (reread ? void model.test(c, reread) : void send(c)),
              },
            ]}
          />
        )
      },
    },
  ]
  const detail = list.items.find((c) => c.id === view)
  const issue =
    attempt?.channel ?? list.items.find((c) => c.lastTest && c.lastTest.status !== 'succeeded')
  const result = issue && resultOf(issue)
  const number = attempt?.requestId || result?.requestId
  const received = !attempt?.message && !attempt?.busy && result?.status === 'succeeded'
  const failed = result?.status === 'failed'

  const addressNotice =
    !address.isFetching &&
    (address.data === 'missing' ? (
      <Notice
        type="warning"
        action={write && <Link to="/console/admin/integrations/runtime">{F.runtime}</Link>}
      >
        {F.missing}
      </Notice>
    ) : (
      (address.data === 'unknown' || address.data === 'denied') && (
        <Notice
          action={
            address.data === 'unknown' && (
              <Button variant="link" onClick={() => void address.refetch()}>
                {F.retry}
              </Button>
            )
          }
        >
          {address.data === 'denied' ? F.noAccess : F.unknown}
        </Notice>
      )
    ))
  const notice =
    addressNotice || model.error || statusError || issue ? (
      <div className="flex flex-col gap-3">
        {addressNotice}
        {(!!model.error || statusError) && (
          <Notice
            type="error"
            action={
              <Button variant="link" onClick={() => void model.refresh()}>
                {N.retry}
              </Button>
            }
          >
            {N.unavailable}
          </Notice>
        )}
        {issue && (
          <Notice
            type={attempt?.busy ? 'info' : received ? 'success' : failed ? 'error' : 'warning'}
            title={<span className="[overflow-wrap:anywhere]">{issue.name}</span>}
          >
            <span className="[overflow-wrap:anywhere]">
              {attempt?.busy && !result?.retry
                ? attempt.testId
                  ? N.accepted
                  : C.testing
                : (attempt?.message ?? (result ? testSummary(issue, result) : N.unknown))}
            </span>
            {result && (
              <>
                {' '}
                <Time value={result.finishedAt ?? result.createdAt} />
              </>
            )}
            {number && (
              <>
                {' '}
                <span className="whitespace-nowrap">
                  {N.requestId} <CopyText value={number} />
                </span>
              </>
            )}
          </Notice>
        )}
      </div>
    ) : null

  return (
    <>
      <DataTable<Channel>
        id="admin.notificationChannels"
        variant="bare"
        ariaLabel={N.title}
        toolbar={{
          onRefresh: () => {
            void model.refresh()
            void address.refetch()
          },
          refreshing: refreshing || address.isFetching,
          actions: list.items.length > 0 && add,
        }}
        notice={notice}
        data={list.items}
        columns={columns}
        query={{ ...LOADED, isFetching: refreshing }}
        rowKey={(c) => c.id}
        empty={{ title: N.empty, description: write ? F.empty : N.readOnly, action: add }}
      />
      {/* 确认层与抽屉同寿命，避免重开时旧确认层被新抽屉挡住。 */}
      {write && editor && (
        <ConfirmProvider>
          <NotificationDrawer
            original={editor === 'new' ? undefined : editor}
            list={list}
            model={model}
            onClose={() => setEditor(undefined)}
            onSaved={(item, confirmed) => {
              setEditor(undefined)
              if (confirmed) {
                setSaved(item.id)
                void toast.success(N.saved)
              } else void toast.warning(N.saveRefresh)
            }}
          />
        </ConfirmProvider>
      )}
      {detail && (
        <FormDrawer
          open
          readOnly
          title={N.view}
          onClose={() => setView(undefined)}
          onSubmit={() => undefined}
        >
          <ChannelDetails item={detail} />
        </FormDrawer>
      )}
    </>
  )
}
