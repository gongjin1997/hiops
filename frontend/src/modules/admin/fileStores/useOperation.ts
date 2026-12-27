import { useEffect, useRef, useState } from 'react'

// A write belongs to this mounted actor, permission and environment. Never queue secret form data in the mutation cache.
export function useOperation() {
  const current = useRef<AbortController | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => () => current.current?.abort(), [])

  async function run<T>(
    request: (signal: AbortSignal) => Promise<T>,
    success: (result: T) => void,
    fail: (error: unknown) => void,
  ) {
    if (current.current) return
    const controller = new AbortController()
    current.current = controller
    setBusy(true)
    try {
      const result = await request(controller.signal)
      if (!controller.signal.aborted) success(result)
    } catch (error) {
      if (!controller.signal.aborted) fail(error)
    } finally {
      current.current = null
      if (!controller.signal.aborted) setBusy(false)
    }
  }
  return { busy, run }
}
