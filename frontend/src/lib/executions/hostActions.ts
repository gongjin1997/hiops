// 只识别已有专用控件的契约。行顺序与必填标志仍取自服务端。
export type Shape = Record<string, boolean>
export const files: Record<string, Shape> = {
  copyFile: { srcPath: true, destPath: true },
  deleteFile: { filePath: true },
  sedProfile: { filePath: true, oldStr: true, newStr: true },
  uncompress: { filePath: true, destPath: true },
  updatePermissions: { filePath: true, mode: false, owner: false },
}
export const accounts: Record<string, Shape> = {
  addGroup: { groupName: true, gid: false },
  delGroup: { groupName: true },
  addUser: { userName: true, password: true, groupName: false },
  delUser: { userName: true },
  updateUser: { userName: true, groupName: false, password: false },
}
export const fileAction = (type: string) => Object.hasOwn(files, type)
export const hostAction = (type: string) => fileAction(type) || Object.hasOwn(accounts, type)
