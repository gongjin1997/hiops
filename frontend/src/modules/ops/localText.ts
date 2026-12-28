// 从本机读一个文本文件放进输入框（页面设计「文件分发」）。二进制读成文字只会得到乱码，超过请求上限的提交不出去，都在这里挡住。
import { msg } from '@/i18n'

const D = msg.ops.dispatch
/** 内联内容跟着请求一起提交，请求体最大 2 MiB；转义以后会变长，这里留一半余量 */
export const localTextLimit = 1024 * 1024

/** 读不了时抛出可以直接给人看的说明。 */
export async function readLocalText(file: File): Promise<string> {
  if (file.size > localTextLimit) throw new Error(D.localTooLarge)
  let text: string
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(await file.arrayBuffer())
  } catch {
    throw new Error(D.localNotText)
  }
  if (text.includes('\0')) throw new Error(D.localNotText)
  return text
}
