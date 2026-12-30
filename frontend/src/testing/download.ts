import { onTestFinished, vi } from 'vitest'

/** jsdom 不下载文件。记录下载链接指向的文件和名称，让测试核对实际字节。 */
export function captureDownloads() {
  const saved: { name: string; url: string; blob: Blob }[] = []
  const blobs = new Map<string, Blob>()
  let next = 0
  const create = vi.spyOn(URL, 'createObjectURL').mockImplementation((value) => {
    const url = `blob:local-${next++}`
    blobs.set(url, value as Blob)
    return url
  })
  const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation((url) => {
    blobs.delete(url)
  })
  const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
    this: HTMLAnchorElement,
  ) {
    const blob = blobs.get(this.href)
    if (!blob) throw new Error('下载链接没有对应的文件')
    saved.push({ name: this.download, url: this.href, blob })
  })
  onTestFinished(() => {
    click.mockRestore()
    revoke.mockRestore()
    create.mockRestore()
  })
  return saved
}

export const blobBytes = (blob: Blob) =>
  new Promise<Uint8Array>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(new Uint8Array(reader.result as ArrayBuffer))
    reader.onerror = () => reject(reader.error)
    reader.readAsArrayBuffer(blob)
  })
