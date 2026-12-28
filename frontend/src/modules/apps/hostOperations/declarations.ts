// 主机操作步骤的种类和内置的输入控件。字段、必填和是否可用都由服务端的步骤库给出。
import type { DeployStepType } from '@/api/schema'

const files: Record<string, string[]> = {
  copyFile: ['srcPath', 'destPath'],
  deleteFile: ['filePath'],
  sedProfile: ['filePath', 'oldStr', 'newStr'],
  uncompress: ['filePath', 'destPath'],
  updatePermissions: ['filePath', 'mode', 'owner'],
}
const accounts = ['addGroup', 'delGroup', 'addUser', 'delUser', 'updateUser']

export const fileAction = (type: string) => Object.hasOwn(files, type)
export const hostAction = (type: string) => fileAction(type) || accounts.includes(type)
export const secretAction = (type: string) => type === 'addUser' || type === 'updateUser'
export const firstRow = (type: string) => (type === 'sedProfile' ? { newStr: '' } : {})
export const initialConfig = (type: string) =>
  fileAction(type) ? { fileParams: [firstRow(type)] } : {}
export const rowField = (type: string, key: string) => fileAction(type) && files[type].includes(key)
export const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === 'object' && !Array.isArray(v)

export const stepType = (registry: DeployStepType[] | undefined, type: string) =>
  registry?.find((d) => d.type === type)
/** 本环境还不能用这类步骤时，去哪里补条件。 */
export const fixPath = (d: DeployStepType) => (d.available ? undefined : d.fixPath)
