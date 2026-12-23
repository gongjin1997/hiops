import type { StepInputField, StepTypeDescriptor } from '../api'

// 只识别已有专用控件的契约。行顺序与必填标志仍取自服务端。
type Shape = Record<string, boolean>
const files: Record<string, Shape> = {
  copyFile: { srcPath: true, destPath: true },
  deleteFile: { filePath: true },
  sedProfile: { filePath: true, oldStr: true, newStr: true },
  uncompress: { filePath: true, destPath: true },
  updatePermissions: { filePath: true, mode: false, owner: false },
}
const accounts: Record<string, Shape> = {
  addGroup: { groupName: true, gid: false },
  delGroup: { groupName: true },
  addUser: { userName: true, password: true, groupName: false },
  delUser: { userName: true },
  updateUser: { userName: true, groupName: false, password: false },
}
export const fileAction = (type: string) => Object.hasOwn(files, type)
export const hostAction = (type: string) => fileAction(type) || Object.hasOwn(accounts, type)
export const secretAction = (type: string) => type === 'addUser' || type === 'updateUser'
export const firstRow = (type: string) => (type === 'sedProfile' ? { newStr: '' } : {})
export const initialConfig = (type: string) =>
  fileAction(type) ? { fileParams: [firstRow(type)] } : {}
export const rowField = (type: string, key: string) =>
  fileAction(type) && Object.hasOwn(files[type], key)
export const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === 'object' && !Array.isArray(v)

function matches(fields: StepInputField[] | undefined, shape: Shape): boolean {
  if (
    !Array.isArray(fields) ||
    fields.length !== Object.keys(shape).length ||
    new Set(fields.map((f) => f?.key)).size !== fields.length
  )
    return false
  return fields.every((f) => {
    if (
      !f ||
      !Object.hasOwn(shape, f.key) ||
      shape[f.key] !== f.required ||
      f.choice ||
      f.requiredFor?.length
    )
      return false
    const kind =
      f.key === 'hosts'
        ? 'hosts'
        : f.key === 'fileParams'
          ? 'array'
          : f.key === 'password'
            ? 'password'
            : 'string'
    return (
      f.type === kind &&
      (kind === 'password' || !f.unavailableReason) &&
      (kind === 'array' || !f.fields?.length)
    )
  })
}

export function supported(d?: StepTypeDescriptor) {
  if (
    !d ||
    !hostAction(d.type) ||
    d.deprecated ||
    d.category !== 'host' ||
    d.targetsHosts !== true ||
    typeof d.available !== 'boolean' ||
    !Array.isArray(d.requires) ||
    !d.requires.includes('host_channel') ||
    !d.requires.includes('registered_script') ||
    (d.available && d.unavailableReason)
  )
    return false
  const file = fileAction(d.type)
  if (
    !matches(d.inputFields, {
      hosts: true,
      execUser: true,
      ...(file ? { fileParams: true } : accounts[d.type]),
    })
  )
    return false
  if (file)
    return matches(d.inputFields?.find((f) => f.key === 'fileParams')?.fields, files[d.type])
  return !(
    d.type === 'addUser' &&
    d.available &&
    d.inputFields?.some((f) => f.key === 'password' && f.unavailableReason)
  )
}

export function unique(registry: StepTypeDescriptor[] | undefined, type: string) {
  const list = registry?.filter((d) => d.type === type)
  return list?.length === 1 && supported(list[0]) ? list[0] : undefined
}

export function fixPath(env: string, d: StepTypeDescriptor) {
  if (!env || env === '.' || env === '..' || d.available !== false || d.deprecated || !d.fixPath)
    return
  const base = '/console/env/' + encodeURIComponent(env)
  const admin = '/console/admin/environments/' + encodeURIComponent(env)
  if (d.type === 'containerDeploy' && d.fixPath === admin + '/k8s') return d.fixPath
  if (d.type === 'sqlTool' && d.fixPath === admin + '/database-connections') return d.fixPath
  if (hostAction(d.type) && d.fixPath === admin) return d.fixPath
  if (hostAction(d.type) || d.type === 'script' || d.type === 'sendFile') {
    if (d.fixPath === base + '/assets/nodes' || d.fixPath === base + '/ops/scripts')
      return d.fixPath
  }
}
