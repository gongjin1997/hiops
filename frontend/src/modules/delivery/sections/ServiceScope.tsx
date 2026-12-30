import { useId, useMemo, useState } from 'react'
import { msg } from '@/i18n'
import {
  Button,
  Checkbox,
  EmptyState,
  ErrorState,
  Field,
  Hint,
  Loading,
  Notice,
  SearchInput,
  Select,
} from '@/kit'
import { projectReadOnly } from '@/lib/overview/projectStage'
import { type DeliveryProject, useLiveInventory, useProductVersion } from '../api'
import { draftDependencies, type Dependency, type ProjectScope } from '../projectScope'
import { planRows, projectAllows, tierOrder } from '../util'
import L from '../planMessages.json'
import { StepActions } from './StepActions'

const D = msg.delivery
export type ScopeProps = {
  env: string
  project: DeliveryProject
  canWrite: boolean
  scope: ProjectScope
}
type Candidate = { name: string; tier?: string; dependsOn?: string[] }

// 部署范围取版本定义。调测没有目标版本，按现网服务去重。冻结后按原计划展示。
export function ServiceScope({ env, project, canWrite, scope }: ScopeProps) {
  const live = project.scenario === 'dialingTest'
  const frozen = live && (projectReadOnly(project) || project.planFrozen)
  const version = useProductVersion(live ? undefined : project.targetVersionId)
  const editable = canWrite && projectAllows(project, 'plan') && !project.planFrozen
  const partial = (scope.draft?.selectedServices ?? project.selectedServices)?.length
  const inventory = useLiveInventory(env, project.product, live ? !frozen : !!partial && editable)
  const source = live ? inventory : version
  const services = useMemo<Candidate[]>(() => {
    if (!live) return version.data?.services ?? []
    const rows = frozen
      ? planRows(project)
      : (inventory.data ?? []).filter((it) => it.envId === env && it.product === project.product)
    return [...new Set(rows.map((it) => it.serviceName))].map((name) => ({ name, tier: L.live }))
  }, [live, version.data, inventory.data, env, project, frozen])
  const [search, setSearch] = useState('')
  const groupId = useId()
  const allNames = useMemo(() => services.map((sv) => sv.name), [services])
  const saved = project.selectedServices
  const selected = scope.draft?.selectedServices ?? (saved?.length ? saved : allNames)
  const selectedSet = useMemo(() => new Set(selected), [selected])
  const forced =
    project.scenario === 'upgrade'
      ? (scope.draft?.forceReinstallServices ?? project.forceReinstallServices ?? [])
      : undefined
  const hasAll = allNames.length > 0 && allNames.every((name) => selectedSet.has(name))
  const selectServices = (next: Set<string>) => {
    scope.select({
      selectedServices: [...next],
      forceReinstallServices: forced?.filter((name) => next.has(name)),
    })
  }
  const { checks, include } = useMemo(() => {
    const existing = new Set(
      (inventory.data ?? [])
        .filter(
          (it) =>
            it.envId === env &&
            it.product === project.product &&
            it.versionId &&
            it.version &&
            it.runningReplicas > 0,
        )
        .map((it) => it.serviceName),
    )
    return draftDependencies(services, selectedSet, existing)
  }, [env, project.product, services, selectedSet, inventory.data])
  const grouped = useMemo(() => {
    const kw = search.trim().toLowerCase()
    const map = new Map<string, string[]>()
    for (const sv of services) {
      if (kw && !sv.name.toLowerCase().includes(kw)) continue
      const tier = sv.tier || 'M2'
      const arr = map.get(tier) ?? []
      arr.push(sv.name)
      map.set(tier, arr)
    }
    return [...map.entries()].sort((a, b) => tierOrder(a[0]) - tierOrder(b[0]))
  }, [services, search])

  const toggle = (name: string) => {
    const set = new Set(selected)
    if (set.has(name)) set.delete(name)
    else set.add(name)
    selectServices(set)
  }

  if (!frozen && source.isLoading) return <Loading />
  if (!frozen && source.error)
    return <ErrorState error={source.error} onRetry={() => void source.refetch()} />
  return (
    <div className="flex flex-col gap-4">
      {(editable || (!saved?.length && scope.draft === null)) && (
        <Hint>
          {editable && (live ? L.liveIntro : D.scene.intro)}
          {!live && !saved?.length && scope.draft === null && L.defaultScope}
          {editable && !live && selected.length > 0 && D.scene.consequence(selected.length)}
        </Hint>
      )}
      {scope.notice && (
        <Notice
          type={scope.error ? 'error' : 'info'}
          action={
            scope.draft !== null &&
            !scope.busy && (
              <Button variant="outline" size="sm" onClick={() => scope.select(null)}>
                {scope.stale ? L.reloadScope : L.restore}
              </Button>
            )
          }
        >
          {scope.notice}
        </Notice>
      )}
      {editable &&
        checks.length > 0 &&
        (inventory.isLoading ? (
          <Loading rows={1} />
        ) : inventory.error ? (
          <ErrorState error={inventory.error} onRetry={() => void inventory.refetch()} />
        ) : (
          <DependencyNotice
            checks={checks}
            action={
              <Button
                variant="outline"
                size="sm"
                disabled={scope.busy || scope.stale}
                onClick={() => selectServices(include())}
              >
                {L.completeScope}
              </Button>
            }
          />
        ))}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <SearchInput value={search} onChange={setSearch} placeholder={D.scene.search} />
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-13 text-muted-foreground">
            {D.scene.selected(selected.length, allNames.length)}
          </span>
          {editable && allNames.length > 0 && (
            <Button
              variant="outline"
              disabled={scope.busy || scope.stale}
              onClick={() => selectServices(new Set(hasAll ? [] : allNames))}
            >
              {hasAll ? L.clearAll : D.scene.selectAll}
            </Button>
          )}
        </div>
      </div>

      {/* 层级是分组，不在卡片里再套一层框（D39）：组名和说明一行，下面是勾选项 */}
      {grouped.length === 0 ? (
        <EmptyState title={live ? L.noLive : D.scene.noServices} />
      ) : (
        grouped.map(([tier, names]) => (
          <div
            key={tier}
            role="group"
            aria-labelledby={`${groupId}-${tier}`}
            className="flex flex-col gap-2"
          >
            <div id={`${groupId}-${tier}`}>
              <span className="font-medium">{tier}</span>{' '}
              <Hint>{D.scene.tierDesc[tier] ?? ''}</Hint>
            </div>
            <div className="grid grid-cols-[repeat(auto-fill,minmax(14rem,1fr))] gap-2">
              {names.map((name) => (
                <Checkbox
                  key={name}
                  disabled={!editable || scope.busy || scope.stale}
                  checked={selectedSet.has(name)}
                  onChange={() => toggle(name)}
                >
                  {name}
                </Checkbox>
              ))}
            </div>
          </div>
        ))
      )}

      {forced && (editable || forced.length > 0) && (
        <Field label={L.reinstall} help={L.reinstallHelp}>
          <Select<string>
            aria-label={L.reinstall}
            multiple
            searchable
            clearable
            maxTags={3}
            placeholder={L.reinstallPlaceholder}
            disabled={
              !editable || scope.busy || scope.stale || !selected.length || !allNames.length
            }
            options={allNames
              .filter((name) => selectedSet.has(name))
              .map((name) => ({ value: name, label: name }))}
            value={forced}
            onChange={(names) =>
              scope.select({ selectedServices: selected, forceReinstallServices: names })
            }
          />
        </Field>
      )}

      {editable && !!scope.draft && allNames.length > 0 && (
        <StepActions>
          <Button
            loading={scope.saving}
            disabled={!selected.length || scope.busy || scope.stale}
            onClick={() =>
              scope.persist({ selectedServices: selected, forceReinstallServices: forced })
            }
          >
            {D.scene.save}
          </Button>
        </StepActions>
      )}
    </div>
  )
}

export function DependencyNotice({
  checks,
  action,
  help,
}: {
  checks: Dependency[]
  action?: React.ReactNode
  help?: boolean
}) {
  const missing = checks.filter((d) => !d.inInventory)
  const used = checks.filter((d) => d.inInventory).map((d) => d.serviceName)
  return (
    <>
      {missing.length > 0 && (
        <Notice type={action ? 'warning' : 'error'} title={L.missingTitle} action={action}>
          {missing.map(({ serviceName, requiredBy }) => (
            <div key={serviceName}>
              {requiredBy?.join(msg.common.listSep)} {L.requires} {serviceName}
            </div>
          ))}
          {help && <div>{L.missingHelp}</div>}
        </Notice>
      )}
      {used.length > 0 && (
        <Notice type="info" title={L.useExisting}>
          {used.join(msg.common.listSep)}
        </Notice>
      )}
    </>
  )
}
