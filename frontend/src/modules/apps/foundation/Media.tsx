import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type {
  DistributionFile,
  FoundationMedia,
  FoundationMediaInput,
  FoundationPlan,
  LinuxRelease,
} from '@/api/schema'
import { releasePackages } from '@/domain/RepositoryFiles/catalog'
import { validFile } from '@/domain/RepositoryFiles/candidates'
import { PackageUploadDrawer } from '@/domain/RepositoryFiles/PackageUploadDrawer'
import { useSoftwarePackages } from '@/domain/RepositoryFiles/warehouse'
import { msg } from '@/i18n'
import {
  Button,
  DescriptionList,
  Field,
  FormDrawer,
  FormModal,
  Hint,
  Input,
  Notice,
  RemoteSelect,
  Select,
  useConfirm,
} from '@/kit'
import { Link } from '@/lib/router'
import { envHref } from '@/lib/env'
import { applies, platformLabel, validDistribution } from '@/domain/RepositoryFiles/platform'
import { useMe, usePermissions } from '@/lib/auth'
import { formatBytes } from '@/lib/format'
import { useAction } from '@/lib/query/action'
import { useHosts } from '@/lib/query/hosts'
import { useIntent } from '../intent'
import { repositoryOptions } from '../sources/RepositoryFile'
import { addMedia, archiveMedia, problem, refresh } from './api'
import { architectures, hostPlatform, isImagePlan, overlaps, type Platform } from './platform'
import T from './messages.json'

export function HostHint({ env, manual }: { env: string; manual?: boolean }) {
  const perms = usePermissions(env)
  return (
    <>
      {manual ? T.noPlatform : T.noNode}{' '}
      {!perms.error && perms.has('cmdb.asset:read') && (
        <Button variant="link" asChild>
          <Link to={envHref(env, 'assets/hosts')}>{T.assetLink}</Link>
        </Button>
      )}
    </>
  )
}

export function MediaFiles({ files }: { files: DistributionFile[] }) {
  return (
    <DescriptionList
      columns={1}
      items={files.map((file) => ({
        label: file.name,
        value: (
          <div className="flex min-w-0 flex-col gap-1 break-all">
            <span>
              {[file.software, file.version, file.platform && platformLabel(file.platform)]
                .filter(Boolean)
                .join(msg.common.titleSep)}
              {msg.common.titleSep}
              <span className="inline-block whitespace-nowrap">{formatBytes(file.sizeBytes)}</span>
            </span>
            <Hint>{file.sha256}</Hint>
          </div>
        ),
      }))}
    />
  )
}

function uploadDefaults(plan: FoundationPlan, ref: string) {
  if (!isImagePlan(plan)) return { name: plan.name, version: plan.version }
  if (!ref) return
  const [name, version] = ref
    .slice(ref.lastIndexOf('/') + 1)
    .split('@', 1)[0]
    .split(':')
  return { name, version }
}

function Upload({
  env,
  close,
  done,
  platform,
  defaults,
}: {
  platform: Platform
  defaults?: { name: string; version: string }
  env: string
  close: () => void
  done: (file: DistributionFile) => void
}) {
  const q = useSoftwarePackages(env)
  const client = useQueryClient()
  return (
    <PackageUploadDrawer
      env={env}
      known={q.data}
      platform={platform}
      defaults={defaults}
      onClose={close}
      read={async () => (await q.refetch({ throwOnError: true })).data ?? []}
      onSaved={(a) => {
        void client.invalidateQueries({ queryKey: releasePackages(env) })
        void client.invalidateQueries({ queryKey: repositoryOptions(env).queryKey })
        done({
          id: a.id,
          software: a.name,
          platform: a.platform,
          name: a.filename,
          version: a.version,
          sha256: a.sha256,
          sizeBytes: a.size,
        })
        close()
      }}
    />
  )
}

function invalidName(f: DistributionFile) {
  return (
    !validFile(f) ||
    f.name.startsWith('.') ||
    f.name.includes('${') ||
    f.name.trim() !== f.name ||
    new TextEncoder().encode(f.name).length > 255
  )
}

const blank: Platform = { arch: '', distribution: { id: '', version: '' } }

export function Media({
  env,
  plan,
  close,
  next,
  target,
}: {
  env: string
  plan: FoundationPlan
  close: () => void
  target?: { host: string; platform: Platform }
  next?: (mediaId: string, host?: string, image?: string) => void
}) {
  const hosts = useHosts(env)
  const confirm = useConfirm()
  const me = useMe()
  const perms = usePermissions(env)
  const canUpload =
    !!me.data?.user.id &&
    !me.error &&
    !perms.error &&
    perms.all('ops.record:read', 'ops.software:write')
  const [upload, setUpload] = useState(false)
  const [platform, setPlatform] = useState(target?.platform ?? blank)
  const [source, setSource] = useState('')
  const image = isImagePlan(plan)
  const [ref, setRef] = useState('')
  const imageRef = ref.trim()
  const [files, setFiles] = useState<DistributionFile[]>([])
  const intent = useIntent()
  const save = useAction(
    (input: FoundationMediaInput) => addMedia(env, plan.id, input, intent.key(env, plan.id, input)),
    {
      invalidate: refresh(env),
      success: T.mediaDone,
      errorToast: false,
      onSuccess: (media) => {
        if (!next) return close()
        const h = hosts.data?.find(
          (item) => item.id === source && item.nodeId && !item.nodeDisabled,
        )
        next(media.id, h?.hostName, media.imageRef)
      },
    },
  )
  const remove = useAction(
    (id: string) => archiveMedia(env, plan.id, id, intent.key(env, plan.id, id)),
    {
      invalidate: refresh(env),
      success: T.mediaRemoved,
      errorToast: false,
      onSuccess: intent.reset,
    },
  )
  const Dialog = target ? FormModal : FormDrawer
  const busy = save.isPending || remove.isPending
  const { distribution: d, arch } = platform
  const options = (hosts.data ?? []).flatMap((h) => {
    const p = hostPlatform(h)
    return p
      ? [
          {
            value: h.id,
            label: [h.hostName, platformLabel(p)].filter(Boolean).join(msg.common.titleSep),
            platform: p,
          },
        ]
      : []
  })
  const conflict = overlaps(plan.media, platform, imageRef)
  const validRef = !image || /^[^@\s]+\/[^@\s]+:[\w.-]+@sha256:[a-f0-9]{64}$/.test(imageRef)
  const invalid = d.id && d.version && !validDistribution(d)
  const hasPlatform = !!arch && validDistribution(d)
  const incompatible = (f: DistributionFile) =>
    !!(f.platform && hasPlatform && !applies(f.platform, platform, false))
  const wrongPlatform = files.some(incompatible)
  const fileError =
    files.some(invalidName) || new Set(files.map((f) => f.name)).size !== files.length
  const ready =
    hasPlatform &&
    validRef &&
    !wrongPlatform &&
    !conflict &&
    files.length > 0 &&
    !fileError &&
    !busy &&
    !upload
  function setPart(key: keyof LinuxRelease, value: string) {
    setSource('')
    setPlatform({ arch, distribution: { ...d, [key]: key === 'id' ? value.toLowerCase() : value } })
  }
  const discard = (item: FoundationMedia) =>
    void confirm({
      title: T.mediaRemove,
      content: (
        <div className="flex flex-col gap-3">
          <p>{platformLabel(item)}</p>
          {item.imageRef && <p className="break-all">{item.imageRef}</p>}
          <p>{T.mediaRemoveHint}</p>
        </div>
      ),
      danger: true,
      okText: T.discard,
      onOk: () => remove.mutateAsync(item.id),
    })
  function submit() {
    if (ready)
      save.mutate({
        ...platform,
        imageRef: image ? imageRef : undefined,
        files: files.map(({ id, sha256 }) => ({ id, sha256 })),
      })
  }
  const update = (ids: string[], found: DistributionFile[]) => {
    const all = new Map(
      [...files, ...found].map(({ id, name, software, version, sha256, sizeBytes, platform }) => [
        id,
        { id, name, software, version, sha256, sizeBytes, platform },
      ]),
    )
    setFiles(ids.flatMap((id) => all.get(id) ?? []))
  }
  return (
    <>
      <Dialog
        open
        title={T.mediaTitle.replace('{name}', plan.name + ' ' + plan.version)}
        onClose={close}
        submitDisabled={!ready}
        submitting={busy}
        dirty={
          !!ref ||
          !!files.length ||
          (!target && !!(arch || d.id || d.version || d.variant || d.build))
        }
        onSubmit={submit}
        submitText={target ? T.returnToInstall : next ? T.mediaNext : T.mediaAdd}
        error={problem(save.error) ?? problem(remove.error)}
      >
        <div className="flex flex-col gap-4">
          {target ? (
            <DescriptionList
              columns={2}
              items={[
                { label: T.host, value: target.host },
                { label: T.mediaScope, value: platformLabel(platform) },
              ]}
            />
          ) : (
            <>
              <Hint>{T.mediaHint}</Hint>
              <Field
                label={T.mediaHost}
                help={
                  problem(hosts.error) ??
                  (hosts.isSuccess && !options.length ? <HostHint env={env} manual /> : undefined)
                }
              >
                <Select
                  aria-label={T.mediaHost}
                  emptyText={T.noPlatform}
                  searchable
                  loading={hosts.isLoading}
                  options={options}
                  value={source || undefined}
                  placeholder={T.manual}
                  onChange={(value) => {
                    setSource(value)
                    setPlatform(options.find((o) => o.value === value)?.platform ?? blank)
                  }}
                />
              </Field>
              <div className="grid gap-4 md:grid-cols-3">
                <Field label={T.mediaDistro} required>
                  <Input
                    aria-label={T.mediaDistro}
                    placeholder={T.mediaDistroHint}
                    value={d.id}
                    onChange={(e) => setPart('id', e.target.value)}
                  />
                </Field>
                <Field label={T.mediaRelease} required>
                  <Input
                    aria-label={T.mediaRelease}
                    placeholder={T.mediaReleaseHint}
                    value={d.version}
                    onChange={(e) => setPart('version', e.target.value)}
                  />
                </Field>
                <Field label={T.mediaArch} required>
                  <Select
                    aria-label={T.mediaArch}
                    options={architectures}
                    placeholder={T.mediaArchPrompt}
                    value={arch || undefined}
                    onChange={(value) => {
                      setSource('')
                      setPlatform({ distribution: d, arch: value })
                    }}
                  />
                </Field>
              </div>
              <div className="grid gap-4 md:grid-cols-2">
                <Field label={T.mediaVariant}>
                  <Input
                    aria-label={T.mediaVariant}
                    placeholder={T.variantHint}
                    value={d.variant ?? ''}
                    onChange={(e) => setPart('variant', e.target.value)}
                  />
                </Field>
                <Field label={T.mediaBuild}>
                  <Input
                    aria-label={T.mediaBuild}
                    placeholder={T.buildHint}
                    value={d.build ?? ''}
                    onChange={(e) => setPart('build', e.target.value)}
                  />
                </Field>
              </div>
            </>
          )}
          {image && (
            <Field
              label={T.imageRef}
              required
              help={T.imageHint}
              error={ref && !validRef ? T.imageInvalid : undefined}
            >
              <Input
                aria-label={T.imageRef}
                value={ref}
                onChange={(e) => setRef(e.target.value)}
                placeholder={T.imageSample}
              />
            </Field>
          )}
          {(invalid || conflict) && (
            <Notice type="warning">
              {invalid ? T.mediaInvalid : image ? T.imageConflict : T.mediaConflict}
            </Notice>
          )}
          <Field
            label={T.mediaFiles}
            required
            error={fileError ? T.mediaDuplicate : wrongPlatform ? T.mediaIncompatible : undefined}
            help={
              <>
                {image ? T.imageFile : T.mediaFileHint}{' '}
                {canUpload && (
                  <Button
                    variant="link"
                    disabled={!hasPlatform || conflict}
                    onClick={() => setUpload(true)}
                  >
                    {T.mediaUpload}
                  </Button>
                )}
              </>
            }
          >
            {image ? (
              <RemoteSelect<DistributionFile>
                {...repositoryOptions(env)}
                aria-label={T.mediaFiles}
                value={files[0]?.id}
                labels={Object.fromEntries(files.map((f) => [f.id, f.name]))}
                onChange={(_, file) => update(file ? [file.id] : [], file ? [file] : [])}
                itemDisabled={(item) => (incompatible(item) ? T.mediaIncompatible : undefined)}
              />
            ) : (
              <RemoteSelect<DistributionFile>
                multiple
                {...repositoryOptions(env)}
                aria-label={T.mediaFiles}
                labels={Object.fromEntries(files.map((f) => [f.id, f.name]))}
                value={files.map((f) => f.id)}
                onChange={update}
                itemDisabled={(item) =>
                  incompatible(item)
                    ? T.mediaIncompatible
                    : files.some((f) => f.id !== item.id && f.name === item.name)
                      ? T.mediaDuplicate
                      : undefined
                }
              />
            )}
          </Field>
          {!!files.length && <MediaFiles files={files} />}
          {!target && !!plan.media?.length && <div className="font-medium">{T.mediaPresent}</div>}
          {!target &&
            plan.media?.map((m) => (
              <div key={m.id} className="flex flex-col gap-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="min-w-0 break-all">{platformLabel(m)}</span>
                  <Button variant="link" disabled={busy} onClick={() => discard(m)}>
                    {T.discard}
                  </Button>
                </div>
                {m.imageRef && <span className="break-all">{m.imageRef}</span>}
                <MediaFiles files={m.files} />
              </div>
            ))}
        </div>
      </Dialog>
      {upload && canUpload && (
        <Upload
          env={env}
          platform={platform}
          defaults={uploadDefaults(plan, validRef ? imageRef : '')}
          close={() => setUpload(false)}
          done={(file) =>
            update(image ? [file.id] : [...new Set([...files.map((f) => f.id), file.id])], [file])
          }
        />
      )}
    </>
  )
}
