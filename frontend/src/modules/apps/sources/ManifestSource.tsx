import { useState } from 'react'

import { ManifestPreview } from '@/domain/Manifests/ManifestPreview'
import { useManifestRevisions, useManifests } from '@/domain/Manifests/requests'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { errorText } from '@/lib/query/action'
import { changed, fieldError, text } from '../stepInputs'
import type { SourceProps } from './props'
import L from './messages.json'
import { Button, Drawer, Field, Notice, Select } from '@/kit'

/** 容器部署用哪个服务的哪份清单修订。换服务时默认选它当前生效的修订。 */
export function ManifestSource({ env, config, issues, readOnly, update }: SourceProps) {
  const perms = usePermissions(env)
  const service = text(config.serviceName)
  const revisionId = text(config.manifestRevisionId)
  const services = useManifests(env)
  const revisions = useManifestRevisions(env, service || undefined)
  const [open, setOpen] = useState(false)
  const choices = (revisions.data?.items ?? []).filter(
    (r) => r.status === 'active' || r.status === 'superseded',
  )
  const failure = services.error ?? revisions.error
  const errors = {
    service: fieldError(issues, 'serviceName'),
    revision: fieldError(issues, 'manifestRevisionId'),
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="grid gap-x-6 gap-y-5 lg:grid-cols-2">
        <Field label={L.service} required data-field="serviceName" error={errors.service}>
          <Select
            aria-label={L.service}
            aria-invalid={!!errors.service}
            searchable
            disabled={readOnly}
            placeholder={L.serviceSearch}
            emptyText={L.noService}
            loading={services.isLoading}
            value={service || undefined}
            options={(services.data?.items ?? []).map((s) => ({ value: s.serviceName }))}
            onChange={(name) => {
              if (name === service) return
              const active = services.data?.items.find((s) => s.serviceName === name)
              update(
                changed(
                  { ...config, serviceName: name },
                  'manifestRevisionId',
                  active?.activeRevision?.id,
                ),
              )
            }}
          />
        </Field>
        <Field label={L.revision} required data-field="manifestRevisionId" error={errors.revision}>
          <Select
            aria-label={L.revision}
            aria-invalid={!!errors.revision}
            disabled={readOnly || !service}
            loading={revisions.isLoading}
            value={revisionId || undefined}
            options={choices.map((r) => ({
              value: r.id,
              label: [
                msg.config.files.manifests.revLabel(r.revision),
                r.status === 'active' ? L.active : L.superseded,
                r.sourceVersion,
              ]
                .filter(Boolean)
                .join(msg.common.titleSep),
            }))}
            onChange={(id) => update({ ...config, manifestRevisionId: id })}
          />
        </Field>
      </div>
      {failure && !readOnly && <Notice type="warning">{errorText(failure)}</Notice>}
      {service &&
        revisionId &&
        perms.all('config.file:read', 'delivery.project:read', 'delivery.param:read') && (
          <div>
            <Button variant="outline" size="sm" onClick={() => setOpen(true)}>
              {L.preview}
            </Button>
          </div>
        )}
      {open && (
        <Drawer open title={L.preview} size={960} onClose={() => setOpen(false)}>
          <ManifestPreview
            env={env}
            service={service}
            revisionId={revisionId}
            sourceVersionId={choices.find((r) => r.id === revisionId)?.sourceVersionId}
            namespace={text(config.namespace)}
            notice={<Notice>{L.previewNotice}</Notice>}
          />
        </Drawer>
      )}
    </div>
  )
}
