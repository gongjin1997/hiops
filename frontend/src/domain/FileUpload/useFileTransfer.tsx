import { useLayoutEffect, useRef, useState } from 'react'
import { TransferProgress } from './TransferProgress'
import { uploadFile, type Progress } from '@/lib/transfer/upload'
import { checkSignal } from '@/lib/transfer/worker'
import t from '@/lib/transfer/messages.json'

export function useFileTransfer(base: string) {
  const current = useRef<AbortController | null>(null)
  const [value, setValue] = useState<Progress>()
  useLayoutEffect(() => () => current.current?.abort(), [base])
  async function send<T>(blob: Blob, commit: (id: string, signal: AbortSignal) => Promise<T>) {
    current.current?.abort()
    const task = new AbortController()
    const { signal } = task
    current.current = task
    try {
      const receipt = await uploadFile(base, blob, signal, (progress) => {
        if (!signal.aborted) setValue(progress)
      })
      checkSignal(signal)
      setValue(undefined)
      return await commit(receipt.uploadId, signal)
    } catch (e) {
      if (signal.aborted) throw new Error(t.resume)
      throw e
    } finally {
      if (current.current === task) {
        current.current = null
        setValue(undefined)
      }
    }
  }
  return {
    send,
    progress: <TransferProgress value={value} pause={() => current.current?.abort()} />,
  }
}
