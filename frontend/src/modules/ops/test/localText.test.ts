import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { localTextLimit, readLocalText } from '../localText'

const D = msg.ops.dispatch
const file = (...parts: (string | Uint8Array<ArrayBuffer>)[]) => new File(parts, 'app.conf')

it('文本原样读入，空文件也算文本', async () => {
  expect(await readLocalText(file('端口=8080\n'))).toBe('端口=8080\n')
  expect(await readLocalText(file(''))).toBe('')
})

it('二进制、别的编码和超过 1 MiB 的文件不读进输入框，各说各的原因', async () => {
  await expect(readLocalText(file(new Uint8Array([0xc4, 0xe3])))).rejects.toThrow(D.localNotText)
  await expect(readLocalText(file('a\0b'))).rejects.toThrow(D.localNotText)
  await expect(readLocalText(file('a'.repeat(localTextLimit + 1)))).rejects.toThrow(D.localTooLarge)
})
