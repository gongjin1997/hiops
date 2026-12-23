// 平台升级（docs/design/页面设计.md 7.10，P3/P7）：升级遗留卡片、当前版本与候选包检测、L3 启动升级、详情确认与日志、升级历史。
import { useEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { useAction } from '@/lib/query/action'
import { statusOf as libStatusOf } from '@/lib/status'
import {
  adminApi,
  adminKeys,
  usePlatformUpgrades,
  useUpgradeDetail,
  type UpgradeHistoryItem,
  type UpgradeDetailResponse,
  type UpgradeListResponse,
} from '../api'
import { UpgradeLeftovers } from '../UpgradeLeftovers'
import L from '../upgradeMessages.json'
import {
  Button,
  type Column,
  ConfirmProvider,
  CopyText,
  DataTable,
  DescriptionList,
  FormDrawer,
  Hint,
  Loading,
  Modal,
  Mono,
  NameLink,
  Notice,
  PageLoading,
  Panel,
  RowActions,
  SectionTitle,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const UP = msg.admin.upgrade
const C = msg.admin.common

type Info = UpgradeDetailResponse['info']
type RecordData = UpgradeHistoryItem | Info
type Action = 'confirm' | 'cancel' | 'clear'
type Review = { row: UpgradeHistoryItem; action: Action }
const fields = [
  'recordKind',
  'eventType',
  'productVersion',
  'versionRecorded',
  'versionSource',
  'buildVersion',
  'canConfirm',
  'canClear',
]
const isLegacy = (r: RecordData) => !fields.some((key) => Object.hasOwn(r, key))
const text = (v: unknown) => (typeof v === 'string' ? v.trim() : '')
const validId = (v: string) =>
  !!text(v) && v === text(v) && v !== '.' && v !== '..' && !/[/\\?#\s]/.test(v)
const schema = (n?: number) => (n && Number.isSafeInteger(n) && n > 0 ? 'V' + n : L.unknown)
const productPattern = /^v?(0|[1-9]\d{0,4})(\.(0|[1-9]\d{0,4})){1,3}(-[A-Za-z0-9.-]{1,32})?$/
const releasePattern = /^(0|[1-9]\d{0,2})(\.(0|[1-9]\d{0,2})){3}$/
const sources = { installation: L.installation, release: L.release, runtime: L.runtime }

function evidence(value: unknown, recorded: unknown, source: unknown) {
  if (
    recorded === true &&
    (source === 'release' || source === 'installation' || source === 'runtime') &&
    productPattern.test(text(value)) &&
    value === text(value)
  ) {
    return { version: value, source: sources[source] }
  }
  return { version: L.unknown, source: L.unknown }
}

function legacyList(data: UpgradeListResponse) {
  return (
    !(
      'currentVersion' in data ||
      'currentVersionRecorded' in data ||
      'currentVersionSource' in data
    ) &&
    Array.isArray(data.history) &&
    data.history.every(isLegacy)
  )
}

function recordVersion(row: RecordData, legacy: boolean) {
  if (legacy && isLegacy(row) && productPattern.test(text(row.version))) {
    return { version: text(row.version), source: L.old }
  }
  return evidence(row.productVersion, row.versionRecorded, row.versionSource)
}

function statusOf(row: RecordData) {
  return ('executionStatus' in row && row.executionStatus) || row.status
}

// V1 lists carry native stage names. Both detail contracts use numeric stages.
function detailStage(info: Info) {
  switch (info.stageNum) {
    case 7:
      return 'manualConfirm'
    case 8:
      return 'install'
    case 15:
      return 'end'
    default:
      return ''
  }
}

function eventLabel(row: RecordData, legacy: boolean) {
  if (row.recordKind === 'upgrade' || (legacy && isLegacy(row))) {
    return statusOf(row) === 'fail' && !row.canceled ? L.failed : L.upgrade
  }
  if (row.recordKind !== 'installation') return L.unknown
  switch (row.eventType) {
    case 'first_install':
      return L.first_install
    case 'rollback':
      return L.rollback
    case 'upgrade':
      return L.upgrade
    case 'install':
      return L.install
    default:
      return L.unknown
  }
}

function description(row: RecordData, legacy: boolean) {
  const supplied = text(row.message) || ('description' in row && text(row.description))
  const { version } = recordVersion(row, legacy)
  const status = statusOf(row)
  if (status === 'fail') return supplied || L.failed
  if (status !== 'success') return supplied || UP.statuses[status] || L.unknown
  if (row.recordKind === 'installation') {
    if (row.eventType === 'first_install') return L.first
    if (row.eventType === 'rollback')
      return version === L.unknown ? L.rolledBack : L.backTo + ' ' + version
    if (row.eventType === 'install' && version === L.unknown) return L.installed
  }
  if (version === L.unknown) return row.recordKind === 'upgrade' ? L.upgraded : L.unknown
  return supplied || (eventLabel(row, legacy) === L.upgrade ? L.to + ' ' + version : L.installed)
}

function stageLabel(stage: string) {
  return stage === 'end' ? L.end : (UP.stages[stage] ?? L.unknown)
}

// Only the four-component offline release format is comparable (internal/upgrade/release.go).
function releaseNumber(value: string) {
  if (typeof value !== 'string' || !releasePattern.test(value)) return 0
  return value.split('.').reduce((total, part) => total * 1000 + Number(part), 0)
}

function candidate(data: UpgradeListResponse) {
  const value = data.candidateVersion
  return data.candidateAvailable === true && releaseNumber(value) > 0 ? value : ''
}

function hasManifest(data: UpgradeListResponse) {
  return (
    'candidateETag' in data ||
    'candidateSchemaVersion' in data ||
    'candidateBinaryDigest' in data ||
    'candidateBundleDigest' in data
  )
}

function startBlock(data: UpgradeListResponse) {
  if (!Array.isArray(data.history)) return L.recheck
  if (hasManifest(data)) {
    if (
      !/^"[0-9a-f]{64}"$/.test(data.candidateETag ?? '') ||
      !/^[0-9a-f]{64}$/.test(data.candidateBinaryDigest ?? '') ||
      !/^[0-9a-f]{64}$/.test(data.candidateBundleDigest ?? '') ||
      schema(data.candidateSchemaVersion) === L.unknown ||
      schema(data.schemaVersion) === L.unknown
    )
      return L.recheck
    if (
      data.candidateSchemaVersion !== undefined &&
      data.candidateSchemaVersion < data.schemaVersion
    )
      return L.olderSchema
    if (data.candidateBinaryDigest === data.currentDigest) return L.alreadyInstalled
  }
  if (data.history.some((r) => ['waiting', 'queued', 'running'].includes(r.status))) return L.busy
  const current = evidence(
    data.currentVersion,
    data.currentVersionRecorded,
    data.currentVersionSource,
  )
  if (releaseNumber(current.version) >= releaseNumber(candidate(data))) return L.notNewer
  return ''
}

function startable(data: UpgradeListResponse) {
  return candidate(data) && !startBlock(data) ? candidate(data) : ''
}

function retryable(data: UpgradeListResponse, row: UpgradeHistoryItem) {
  return (
    !row.canceled &&
    row.canRetry === true &&
    row.recordKind === 'upgrade' &&
    row.status === 'fail' &&
    row.stage === 'end' &&
    row.version === startable(data) &&
    row.schemaVersion === data.candidateSchemaVersion &&
    row.binaryDigest === data.candidateBinaryDigest &&
    validId(row.id)
  )
}

// Only a complete pre-E06 response may fall back to the old state machine.
function permitted(row: UpgradeHistoryItem, action: Action, legacy: boolean) {
  if (
    !validId(row.id) ||
    legacy !== isLegacy(row) ||
    schema(row.schemaVersion) === L.unknown ||
    !/^[a-f0-9]{64}$/.test(text(row.binaryDigest)) ||
    row.binaryDigest !== text(row.binaryDigest)
  )
    return false
  const { status, stage } = row
  const old = legacy && releasePattern.test(text(row.version))
  const upgrade = row.recordKind === 'upgrade' && row.eventType === 'upgrade'
  if (action === 'cancel' && (legacy || row.canCancel !== true)) return false
  if (action !== 'clear') {
    const target = recordVersion(row, legacy).version
    return (
      stage === 'manualConfirm' &&
      status === 'waiting' &&
      releaseNumber(target) > 0 &&
      target === row.version &&
      (old ||
        (upgrade &&
          row.versionSource === 'release' &&
          row.canConfirm === true &&
          row.canClear === false))
    )
  }
  const installed =
    row.recordKind === 'installation' &&
    eventLabel(row, legacy) !== L.unknown &&
    status === 'success'
  return (
    stage === 'end' &&
    (status === 'success' || status === 'fail') &&
    (old || ((upgrade || installed) && row.canClear === true && row.canConfirm === false))
  )
}

function sameRecord(row: UpgradeHistoryItem, info: Info, legacy: boolean) {
  // In the detail only, waiting and queued are projected to running.
  const visible = row.status === 'waiting' || row.status === 'queued' ? 'running' : row.status
  const stage = detailStage(info)
  if (
    !stage ||
    row.stage !== stage ||
    !text(info.stage) ||
    info.executionStatus !== row.status ||
    info.status !== visible ||
    info.stageStatus !== visible
  )
    return false
  // Never infer a stage from the compatibility label. Reject contradictory native labels.
  if (
    stage === 'end'
      ? info.stage !== 'end'
      : ['manualConfirm', 'install', 'end'].includes(info.stage) && info.stage !== stage
  )
    return false
  if (legacy !== isLegacy(info) || legacy !== isLegacy(row)) return false
  return (
    row.id === info.id &&
    row.canceled === info.canceled &&
    row.recordKind === info.recordKind &&
    row.eventType === info.eventType &&
    row.canConfirm === info.canConfirm &&
    row.canClear === info.canClear &&
    row.version === info.version &&
    row.schemaVersion === info.schemaVersion &&
    row.productVersion === info.productVersion &&
    row.versionRecorded === info.versionRecorded &&
    row.versionSource === info.versionSource &&
    row.binaryDigest === info.binarySha256 &&
    ((legacy && !Object.hasOwn(info, 'binaryDigest')) || row.binaryDigest === info.binaryDigest)
  )
}

function readError(error: unknown) {
  if (isApiError(error) && error.status === 403) return L.denied
  if (isApiError(error) && error.status === 404) return L.missing
  return L.read
}

function Status({ row }: { row: RecordData }) {
  const status = statusOf(row)
  if (row.canceled && status === 'fail') return <StatusDot tone="neutral">{L.abandoned}</StatusDot>
  return (
    <StatusDot tone={libStatusOf('upgrade', status).tone}>
      {Object.hasOwn(UP.statuses, status) ? UP.statuses[status] : L.unknown}
    </StatusDot>
  )
}

/** 版本、编号用等宽字体；“未记录”是文字，用正文字体。 */
function Code({ value }: { value: string }) {
  return value === L.unknown ? value : <Mono>{value}</Mono>
}

function Build({ value }: { value?: string }) {
  const build = text(value)
  return build ? (
    <span role="group" aria-label={L.build}>
      <CopyText value={build} display={build} />
    </span>
  ) : (
    L.unknown
  )
}

export function UpgradePage() {
  const nav = useNavigation(undefined)
  const me = useMe()
  const actor = me.data?.user
  if (nav.isLoading || me.isLoading) return <PageLoading />
  if (
    nav.error ||
    me.error ||
    !actor?.id ||
    !(nav.data?.platformPermissions ?? nav.data?.permissions ?? []).includes(
      'system.upgrade:execute',
    )
  ) {
    return <Notice type="error">{L.denied}</Notice>
  }
  const write = actor.isAdmin === true
  return (
    <ConfirmProvider key={JSON.stringify([actor.id, write])}>
      <UpgradeWorkspace write={write} actorId={actor.id} />
    </ConfirmProvider>
  )
}

function UpgradeWorkspace({ write, actorId }: { write: boolean; actorId: string }) {
  const client = useQueryClient()
  const confirm = useConfirm()
  const [detailId, setDetailId] = useState<string | null>(null)
  const [review, setReview] = useState<Review>()
  const [failure, setFailure] = useState('')
  const [checking, setChecking] = useState(false)
  const locked = useRef(false)
  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  const upgrades = usePlatformUpgrades()
  const detail = useUpgradeDetail(review?.row.id ?? detailId)
  const data = upgrades.error ? undefined : upgrades.data
  const legacy = !!data && legacyList(data)
  const current = evidence(
    data?.currentVersion,
    data?.currentVersionRecorded,
    data?.currentVersionSource,
  )
  const history = Array.isArray(data?.history) ? data.history : []
  const selected = history.find((row) => row.id === detailId)
  const info = detail.error ? undefined : detail.data?.info
  const canWrite = write && !!data && !upgrades.isFetching

  function stillAuthorized() {
    const me = client.getQueryState<Me>(authKeys.me)
    const nav = client.getQueryState<Navigation>(authKeys.navigation(''))
    return (
      mounted.current &&
      write &&
      !me?.error &&
      !nav?.error &&
      me?.data?.user?.id === actorId &&
      me.data.user.isAdmin === true &&
      (nav?.data?.platformPermissions ?? nav?.data?.permissions ?? []).includes(
        'system.upgrade:execute',
      )
    )
  }

  const startUpgrade = useAction(
    async ({ version, tag, retryId }: { version: string; tag?: string; retryId?: string }) => {
      const result = await adminApi.startUpgrade(tag, retryId)
      if (
        !result ||
        !validId(result.id) ||
        result.id === retryId ||
        result.version !== version ||
        result.stage !== 'manualConfirm' ||
        result.status !== 'waiting'
      ) {
        throw new Error(L.unconfirmed)
      }
      return result
    },
    {
      invalidate: [adminKeys.upgrades],
      success: UP.started,
      errorToast: false,
      onSuccess: (result) => setDetailId(result.id),
    },
  )
  const confirmUpgrade = useAction(
    async (id: string) => {
      const result = await adminApi.confirmUpgrade(id)
      if (result?.id !== id || result.status !== 'queued' || result.stage !== 'install')
        throw new Error(L.unconfirmed)
    },
    { invalidate: [adminKeys.upgrades], success: UP.confirmed, errorToast: false },
  )
  const cancelUpgrade = useAction(
    async (id: string) => {
      const result = await adminApi.cancelUpgrade(id)
      if (result?.id !== id || result.status !== 'fail' || result.stage !== 'end')
        throw new Error(L.unconfirmed)
    },
    { invalidate: [adminKeys.upgrades], success: L.canceled, errorToast: false },
  )
  const clearUpgrade = useAction(
    async (id: string) => {
      const result = await adminApi.clearUpgrade(id)
      if (
        !result ||
        typeof result !== 'object' ||
        !('deleted' in result) ||
        result.deleted !== true ||
        !('id' in result) ||
        result.id !== id
      )
        throw new Error(L.unconfirmed)
    },
    { success: UP.cleared, errorToast: false },
  )
  const busy =
    checking ||
    startUpgrade.isPending ||
    confirmUpgrade.isPending ||
    cancelUpgrade.isPending ||
    clearUpgrade.isPending

  function start(version: string, retryId?: string) {
    if (!canWrite || !data || !version || busy) return
    const tag = data.candidateETag
    void confirm({
      title: UP.startTitle(version),
      content: retryId ? L.retryBody : UP.startBody,
      okText: retryId ? L.retryInstall : UP.start,
      warning: true,
      typeToConfirm: version,
      onOk: async () => {
        if (locked.current) throw new Error(L.checking)
        locked.current = true
        try {
          const latest = await upgrades.refetch()
          if (
            !stillAuthorized() ||
            latest.error ||
            !latest.data ||
            startable(latest.data) !== version ||
            tag !== latest.data.candidateETag ||
            latest.data.candidateSchemaVersion !== data.candidateSchemaVersion ||
            latest.data.candidateBinaryDigest !== data.candidateBinaryDigest ||
            latest.data.candidateBundleDigest !== data.candidateBundleDigest ||
            (retryId &&
              !latest.data.history.some((row) => row.id === retryId && retryable(latest.data, row)))
          ) {
            throw new Error(L.recheck)
          }
          try {
            await startUpgrade.mutateAsync({ version, tag, retryId })
          } catch (error) {
            void upgrades.refetch()
            throw error
          }
        } finally {
          locked.current = false
        }
      },
    })
  }

  function allowed(row: UpgradeHistoryItem, action: Action) {
    if (!canWrite || !permitted(row, action, legacy)) return false
    const state = client.getQueryState<UpgradeDetailResponse>(adminKeys.upgradeDetail(row.id))
    const cached = state?.data?.info
    return !state?.error && (!state?.data || (!!cached && sameRecord(row, cached, legacy)))
  }

  function openReview(row: UpgradeHistoryItem, action: Action) {
    if (busy || !allowed(row, action)) return
    setFailure('')
    setReview({ row, action })
  }

  const reviewed = review && history.find((row) => row.id === review.row.id)
  const consistent = !!(
    review &&
    reviewed &&
    info &&
    allowed(reviewed, review.action) &&
    sameRecord(review.row, info, legacy) &&
    sameRecord(reviewed, info, legacy)
  )

  async function submitReview() {
    if (!review || !consistent || busy || locked.current || detail.isFetching || failure) return
    locked.current = true
    setChecking(true)
    const { row, action } = review
    try {
      const [list, record] = await Promise.all([upgrades.refetch(), detail.refetch()])
      if (!mounted.current) return
      const matches = Array.isArray(list.data?.history)
        ? list.data.history.filter((item) => item.id === row.id)
        : []
      const latest = matches.length === 1 ? matches[0] : undefined
      const fresh = record.data?.info
      if (
        !stillAuthorized() ||
        list.error ||
        record.error ||
        !list.data ||
        !latest ||
        !fresh ||
        legacyList(list.data) !== legacy ||
        !sameRecord(row, fresh, legacy) ||
        !sameRecord(latest, fresh, legacy) ||
        !permitted(latest, action, legacy)
      ) {
        setFailure(L.conflict)
        return
      }
      if (action === 'confirm') await confirmUpgrade.mutateAsync(row.id)
      else if (action === 'cancel') await cancelUpgrade.mutateAsync(row.id)
      else {
        await clearUpgrade.mutateAsync(row.id)
        setDetailId(null)
        void upgrades.refetch()
      }
      setReview(undefined)
    } catch (error) {
      setFailure(
        isApiError(error) && error.status === 403
          ? L.denied
          : isApiError(error) && error.status === 409
            ? L.conflict
            : L.unconfirmed,
      )
      void upgrades.refetch()
      void detail.refetch()
    } finally {
      locked.current = false
      if (mounted.current) setChecking(false)
    }
  }

  const historyCols: Column<UpgradeHistoryItem>[] = [
    {
      key: 'ver',
      title: L.version,
      width: 172,
      render: (_, row) => (
        <div className="flex items-center gap-1">
          {validId(row.id) ? (
            <NameLink onClick={() => setDetailId(row.id)}>
              <Mono>{recordVersion(row, legacy).version}</Mono>
            </NameLink>
          ) : (
            <Mono>{recordVersion(row, legacy).version}</Mono>
          )}
          <Hint>
            {eventLabel(row, legacy)}
            {statusOf(row) !== 'success' && ' · ' + L.target}
          </Hint>
        </div>
      ),
    },
    {
      key: 'status',
      title: L.state,
      width: 156,
      render: (_, row) => (
        <div className="flex items-center gap-1">
          <Status row={row} />
          {row.stage !== 'end' && <Hint>{stageLabel(row.stage)}</Hint>}
        </div>
      ),
    },
    {
      key: 'schema',
      title: UP.cols.schema,
      width: 88,
      render: (_, row) => <Code value={schema(row.schemaVersion)} />,
    },
    {
      key: 'msg',
      title: UP.cols.message,
      render: (_, row) => <span title={description(row, legacy)}>{description(row, legacy)}</span>,
    },
    {
      key: 'created',
      title: UP.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, row) => <Time value={row.createdAt} />,
    },
    {
      key: 'finished',
      title: UP.cols.finishedAt,
      width: TIME_WIDTH,
      defaultHidden: true,
      render: (_, row) => <Time value={row.finishedAt} />,
    },
    {
      key: 'ops',
      title: UP.cols.actions,
      width: 146,
      render: (_, row) =>
        validId(row.id) && (
          <RowActions
            actions={[
              allowed(row, 'confirm') && {
                key: 'confirm',
                label: UP.confirmInstall,
                onClick: () => openReview(row, 'confirm'),
              },
              allowed(row, 'clear') && {
                key: 'clear',
                label: UP.clear,
                danger: true,
                onClick: () => openReview(row, 'clear'),
              },
            ]}
          />
        ),
    },
  ]

  return (
    <>
      {data && (
        <UpgradeLeftovers actorId={actorId} canWrite={canWrite} stillAuthorized={stillAuthorized} />
      )}
      <Panel
        height="fit"
        title={UP.currentTitle}
        extra={
          <div className="flex items-center gap-2">
            <Button
              variant="outline"
              loading={upgrades.isFetching}
              onClick={() => void upgrades.refetch()}
            >
              {UP.checkNow}
            </Button>
            {canWrite && data && startable(data) && (
              <Button loading={startUpgrade.isPending} onClick={() => start(startable(data))}>
                {UP.start}
              </Button>
            )}
          </div>
        }
      >
        {upgrades.isLoading ? (
          <Loading rows={2} />
        ) : !data ? (
          <Notice type="error">{readError(upgrades.error)}</Notice>
        ) : (
          <DescriptionList
            items={[
              { label: L.current, value: <Code value={current.version} /> },
              { label: L.source, value: current.source },
              { label: L.build, value: <Build value={data.currentBuild} /> },
              { label: L.schema, value: <Code value={schema(data.schemaVersion)} /> },
              {
                label: UP.currentDigest,
                value: text(data.currentDigest) ? (
                  <CopyText value={data.currentDigest} head={20} tail={10} />
                ) : (
                  L.unknown
                ),
                span: 2,
              },
              {
                label: L.candidate,
                span: 2,
                value: candidate(data) ? (
                  <div className="flex flex-wrap items-center gap-2">
                    <Mono>{candidate(data)}</Mono>
                    {startBlock(data) && (
                      <span className="text-13 text-muted-foreground">{startBlock(data)}</span>
                    )}
                  </div>
                ) : (
                  <span className="text-13 text-muted-foreground">
                    {data.candidateAvailable
                      ? L.badCandidate
                      : text(data.candidateMessage) || L.notFound}
                  </span>
                ),
              },
              ...(candidate(data) && hasManifest(data)
                ? [
                    {
                      label: L.candidateSchema,
                      value: <Code value={schema(data.candidateSchemaVersion)} />,
                    },
                    {
                      label: L.candidateBinary,
                      value: data.candidateBinaryDigest ? (
                        <CopyText value={data.candidateBinaryDigest} head={12} tail={8} />
                      ) : (
                        L.unknown
                      ),
                    },
                    {
                      label: L.candidateBundle,
                      value: data.candidateBundleDigest ? (
                        <CopyText value={data.candidateBundleDigest} head={12} tail={8} />
                      ) : (
                        L.unknown
                      ),
                    },
                  ]
                : []),
            ]}
          />
        )}
      </Panel>

      {data && (
        <DataTable<UpgradeHistoryItem>
          id="admin.upgradeHistory"
          panel={{ title: L.history }}
          noFoot
          ariaLabel={L.history}
          rowKey={(r) => r.id}
          columns={historyCols}
          data={history}
          query={upgrades}
          empty={{ title: L.noHistory }}
        />
      )}

      {detailId && !upgrades.error && (
        <FormDrawer
          open
          readOnly
          size={720}
          title={L.detail}
          onClose={() => setDetailId(null)}
          onSubmit={() => undefined}
          extraFooter={
            selected &&
            info &&
            !detail.error &&
            !detail.isFetching && (
              <>
                {allowed(selected, 'clear') && (
                  <Button
                    variant="destructive-outline"
                    onClick={() => openReview(selected, 'clear')}
                  >
                    {UP.clear}
                  </Button>
                )}
                {allowed(selected, 'cancel') && (
                  <Button
                    variant="destructive-outline"
                    onClick={() => openReview(selected, 'cancel')}
                  >
                    {L.cancelUpgrade}
                  </Button>
                )}
                {canWrite &&
                  data &&
                  retryable(data, selected) &&
                  sameRecord(selected, info, legacy) && (
                    <Button onClick={() => start(selected.version, selected.id)}>
                      {L.retryInstall}
                    </Button>
                  )}
                {allowed(selected, 'confirm') && (
                  <Button onClick={() => openReview(selected, 'confirm')}>
                    {UP.confirmInstall}
                  </Button>
                )}
              </>
            )
          }
        >
          {detail.isLoading ? (
            <Loading />
          ) : detail.error || !info || info.id !== detailId ? (
            <Notice
              type="error"
              action={
                <Button variant="outline" onClick={() => void detail.refetch()}>
                  {L.retry}
                </Button>
              }
            >
              {detail.error ? readError(detail.error) : L.badDetail}
            </Notice>
          ) : (
            <RecordDetails
              info={info}
              logs={detail.data?.logs ?? []}
              legacy={legacy}
              mismatch={!selected || !sameRecord(selected, info, legacy)}
            />
          )}
        </FormDrawer>
      )}

      {review && (
        <Modal
          open
          title={
            review.action === 'clear'
              ? L.clearTitle
              : review.action === 'cancel'
                ? L.cancelTitle
                : UP.confirmInstallTitle(review.row.version)
          }
          okText={
            review.action === 'clear'
              ? UP.clear
              : review.action === 'cancel'
                ? L.cancelUpgrade
                : UP.confirmInstall
          }
          cancelText={C.cancel}
          danger={review.action !== 'confirm'}
          okDisabled={!consistent || detail.isFetching || !!failure || busy}
          busy={busy}
          locked={busy}
          onClose={() => {
            if (!locked.current) setReview(undefined)
          }}
          onOk={() => void submitReview()}
        >
          <div className="flex flex-col gap-4">
            <div>
              {review.action === 'clear'
                ? L.clearBody
                : review.action === 'cancel'
                  ? L.cancelBody
                  : UP.confirmInstallBody}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <Tag>{eventLabel(review.row, legacy)}</Tag>
              <Mono>{recordVersion(review.row, legacy).version}</Mono>
              <Mono>{review.row.id}</Mono>
            </div>
            {failure || detail.error ? (
              <Notice type="error">{failure || readError(detail.error)}</Notice>
            ) : detail.isFetching || upgrades.isFetching ? (
              <Notice>{L.checking}</Notice>
            ) : (
              !consistent && <Notice type="error">{L.incomplete}</Notice>
            )}
          </div>
        </Modal>
      )}
    </>
  )
}

function RecordDetails({
  info,
  logs,
  legacy,
  mismatch,
}: UpgradeDetailResponse & { legacy: boolean; mismatch: boolean }) {
  const { version, source } = recordVersion(info, legacy)
  const status = statusOf(info)
  const digest = text(info.binaryDigest) || text(info.binarySha256)
  return (
    <div className="flex flex-col gap-4">
      {mismatch && <Notice type="warning">{L.incomplete}</Notice>}
      <DescriptionList
        columns={2}
        items={[
          { label: L.event, value: <Tag>{eventLabel(info, legacy)}</Tag> },
          { label: UP.cols.status, value: <Status row={info} /> },
          {
            label: status === 'success' && !legacy ? L.product : L.target,
            value: <Code value={version} />,
          },
          { label: L.source, value: source },
          {
            label: L.build,
            value: <Build value={status === 'success' ? info.buildVersion : undefined} />,
          },
          { label: L.schema, value: <Code value={schema(info.schemaVersion)} /> },
          {
            label: UP.currentDigest,
            value: digest ? <CopyText value={digest} head={24} tail={12} /> : L.unknown,
            span: 2,
          },
          { label: L.id, value: <Mono>{info.id}</Mono> },
          { label: UP.cols.stage, value: stageLabel(detailStage(info)) },
          { label: UP.cols.createdAt, value: <Time value={info.createdAt || info.beginTime} /> },
          { label: UP.cols.finishedAt, value: <Time value={info.finishedAt || info.endTime} /> },
          { label: UP.cols.message, value: description(info, legacy), span: 2 },
        ]}
      />
      {status !== 'success' && <Notice>{L.attempt}</Notice>}
      <div className="mx-0 my-2 h-px bg-border" />
      <SectionTitle>{UP.logsTitle}</SectionTitle>
      {logs.length === 0 ? (
        <span className="text-13 text-muted-foreground">{UP.noLogs}</span>
      ) : (
        <div>
          {logs.map((lg) => (
            <div key={lg.id} className="flex flex-col gap-1 border-b px-0 py-3 last:border-b-0">
              <div className="flex items-center gap-2 text-13 text-muted-foreground">
                {lg.status === 'canceled' ? (
                  <StatusDot tone="neutral">{L.abandoned}</StatusDot>
                ) : (
                  <StatusDot tone={libStatusOf('upgrade', lg.status).tone}>
                    {Object.hasOwn(UP.statuses, lg.status) ? UP.statuses[lg.status] : L.unknown}
                  </StatusDot>
                )}
                <Time value={lg.createTime} />
              </div>
              <div className="[overflow-wrap:anywhere]">{lg.logText}</div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
