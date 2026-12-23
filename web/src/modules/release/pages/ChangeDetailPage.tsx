// DESIGN 7.12. Only persisted decisions, batch links and release task results carry evidence.
import { useParams, useSearchParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { isApiError } from '@/lib/request/errors'
import { labelOf } from '@/lib/status'
import { StepTree } from '@/domain/StepTree/StepTree'
import { envHref, useRequiredEnvId } from '@/lib/env'
import type { ChangeDecision } from '../api'
import { useAccess, type Access } from '../catalog/access'
import { BatchPanel } from '../changeHistory/BatchPanel'
import { decisions, title } from '../changeHistory/model'
import { useArchive } from '../changeHistory/read'
import M from '../changeHistory/messages.json'
import {
  CopyText,
  DescriptionList,
  ErrorState,
  ForbiddenState,
  Hint,
  Loading,
  Notice,
  ObjectGone,
  ObjectSummary,
  Panel,
  PaneSection,
  Person,
  SectionTitle,
  SplitPanel,
  StatusBadge,
  Time,
  Timeline,
} from '@/kit'

const C = msg.release.changes
const D = C.detailPage
const empty = msg.common.empty

function Records({ rows, missing }: { rows: ChangeDecision[]; missing: string }) {
  return rows.length ? (
    <Timeline
      items={rows.map((h) => ({
        key: String(h.revision),
        title: `${title(h.action) || empty} · ${h.actor || empty}`,
        description: (
          <>
            <div className="text-foreground">
              {M.reason} · {h.reason || empty}
            </div>
            <Hint>
              r{h.revision} · <Time value={h.at} />
            </Hint>
          </>
        ),
        tone: h.action === 'reject' || h.action === 'cancel' ? 'error' : 'neutral',
      }))}
    />
  ) : (
    <Notice>{missing}</Notice>
  )
}

export function ChangeDetailPage() {
  const env = useRequiredEnvId()
  const { id } = useParams<{ id: string }>()
  const access = useAccess(env)
  if (!access || !id) return <ForbiddenState />
  return <Archive key={access.key + id} access={access} id={id} />
}

function Archive({ access, id }: { access: Access; id: string }) {
  const query = useArchive(access, id)
  const [params] = useSearchParams()
  const named = query.data?.plan
  usePageCrumbs([named && { label: named.spec?.name || named.id }])
  const active = params.get('stage') || 'submit'
  if (query.error) {
    if (isApiError(query.error) && query.error.status === 404) {
      return (
        <ObjectGone
          what={D.gone}
          listLabel={D.backList}
          listTo={envHref(access.env, 'release/changes')}
        />
      )
    }
    if (isApiError(query.error) && [401, 403].includes(query.error.status)) {
      return <ForbiddenState />
    }
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }
  if (!query.data)
    return (
      <SplitPanel
        side={
          <PaneSection>
            <Loading />
          </PaneSection>
        }
      >
        <PaneSection>
          <Loading rows={8} />
        </PaneSection>
      </SplitPanel>
    )
  const { plan, history, planned } = query.data
  const { spec } = plan
  const stages = [
    { key: 'submit', label: M.submit },
    { key: 'approval', label: M.approval },
    ...planned.map((batch) => ({
      key: 'batch-' + (batch.index + 1),
      label: C.batchLabel(batch.index),
      batch,
    })),
    { key: 'acceptance', label: M.acceptance },
    { key: 'history', label: M.all },
  ]
  const stage = stages.find((item) => item.key === active)
  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={spec?.name || plan.id}
            meta={plan.state && <StatusBadge domain="change" value={plan.state} />}
            facts={[
              { label: M.id, value: <CopyText value={plan.id} head={8} /> },
              { label: D.facts.app, value: spec?.application },
              { label: D.facts.targetEnv, value: spec?.environment },
              {
                label: D.facts.requester,
                value: <Person name={plan.requesterName || plan.requester} />,
              },
              { label: D.facts.revision, value: plan.revision ? 'r' + plan.revision : empty },
              { label: D.facts.createdAt, value: <Time value={plan.createdAt} /> },
            ]}
          />
          <StepTree
            active={active}
            label={M.scope}
            items={stages.map((item) => ({
              key: item.key,
              label: item.label,
              level: 1,
              state: 'available',
              to: '?stage=' + item.key,
            }))}
          />
        </>
      }
    >
      <Panel variant="plain" title={stage?.label || M.details}>
        <div className="flex flex-col gap-5">
          {!stage ? (
            <Notice type="warning">{M.missingPhase}</Notice>
          ) : 'batch' in stage ? (
            <BatchPanel access={access} plan={plan} batch={stage.batch} />
          ) : active === 'submit' ? (
            <>
              <DescriptionList
                columns={2}
                items={[
                  { label: M.rationale, value: spec?.rationale, span: 'all' },
                  {
                    label: M.artifact,
                    value: spec?.artifactId ? <CopyText value={spec.artifactId} head={8} /> : empty,
                  },
                  {
                    label: M.config,
                    value: spec?.configVersionId ? (
                      <CopyText value={spec.configVersionId} head={8} />
                    ) : (
                      empty
                    ),
                  },
                  { label: M.batchTotal, value: spec?.batches?.length ?? empty },
                  { label: M.type, value: labelOf(M.planKinds, plan.planKind, 'release.planKind') },
                ]}
              />
              <Records rows={decisions(history, 'submit')} missing={M.noSubmit} />
            </>
          ) : active === 'approval' ? (
            <>
              <SectionTitle>{M.review}</SectionTitle>
              <Records rows={decisions(history, 'approval')} missing={M.noDecision} />
            </>
          ) : active === 'acceptance' ? (
            <>
              <DescriptionList
                columns={1}
                items={[{ label: M.criteria, value: spec?.acceptance }]}
              />
              <SectionTitle>{M.actual}</SectionTitle>
              <Records rows={decisions(history, 'acceptance')} missing={M.noAcceptance} />
            </>
          ) : (
            <Records rows={history} missing={D.noHistory} />
          )}
        </div>
      </Panel>
    </SplitPanel>
  )
}
