import type { NodeOpt } from '../api'
import T from './text.json'
import { MAX_RELEASE_NODES } from '../nodeLimit'

type Known = {
  state: 'known'
  application: string
  releaseId: string
  taskId: string
  operation: string
  artifactId: string
  artifactName: string
  artifactVersion: string
  previousArtifactId?: string
  previousArtifactVersion?: string
}
export type Installation =
  Known | { state: 'unknown' | 'unregistered' | 'unavailable'; application: string }
export type Option = Pick<NodeOpt, 'id' | 'name' | 'address' | 'environment' | 'maintenance'> & {
  installation?: Installation
}
export type VersionState = keyof typeof T.versions

const text = (v: unknown) =>
  typeof v === 'string' && !!v.trim() && v.trim() === v && !/\p{Cc}/u.test(v)
export function readInstallation(
  value: Installation | undefined,
  application?: string,
): Installation | undefined {
  if (value === undefined) return
  if (!application || value?.application !== application) throw new Error(T.failed)
  if (value.state === 'unknown' || value.state === 'unregistered' || value.state === 'unavailable')
    return { application, state: value.state }
  if (value.state !== 'known') throw new Error(T.failed)
  const {
    releaseId,
    taskId,
    operation,
    artifactId,
    artifactName,
    artifactVersion,
    previousArtifactId,
    previousArtifactVersion,
  } = value
  if (
    ![releaseId, taskId, operation, artifactId, artifactName, artifactVersion].every(text) ||
    ((previousArtifactId !== undefined || previousArtifactVersion !== undefined) &&
      (!text(previousArtifactId) || !text(previousArtifactVersion)))
  )
    throw new Error(T.failed)
  return {
    state: 'known',
    application,
    releaseId,
    taskId,
    operation,
    artifactId,
    artifactName,
    artifactVersion,
    previousArtifactId,
    previousArtifactVersion,
  }
}

// Classify each node solely from its own confirmed installation relative to the target artifact.
// Do not extrapolate a single upgraded node's previousArtifactId into a fleet-wide predecessor.
export function classify(row: Option, target: string): VersionState {
  const it = row.installation
  if (it?.state === 'unregistered') return 'idle'
  if (!target || it?.state !== 'known') return 'unknown'
  if (it.artifactId === target) return 'v1'
  return 'v3'
}
// “上一版本”按节点分开标：只读这台节点自己的安装记录，没有记录就不写。
export function previousOf(row: Option) {
  const it = row.installation
  return it?.state === 'known' ? it.previousArtifactVersion : undefined
}
export function canShowUpgrade(state: VersionState) {
  return state === 'v2' || state === 'v3'
}
export function stableNodes(selected: string[], old: Option[], current: Option[], target: string) {
  const before = new Map(old.map((n) => [n.id, n]))
  const after = new Map(current.map((n) => [n.id, n]))
  return selected.every((id) => {
    const a = before.get(id),
      b = after.get(id)
    return Boolean(
      a &&
      b &&
      a.environment === b.environment &&
      a.address === b.address &&
      a.name === b.name &&
      !!a.maintenance === !!b.maintenance &&
      JSON.stringify(a.installation) === JSON.stringify(b.installation) &&
      classify(a, target) === classify(b, target),
    )
  })
}
export function toggleSelection(ids: Set<string>, page: string[], add: boolean) {
  const next = new Set(ids)
  for (const id of page) {
    if (add) next.add(id)
    else next.delete(id)
  }
  return next.size <= MAX_RELEASE_NODES ? next : undefined
}
