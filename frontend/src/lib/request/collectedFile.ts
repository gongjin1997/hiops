// The file-collection endpoint needs response headers and redirect rejection before reading any bytes.
// Keep this scoped to the original authenticated download route, never a receipt-supplied URL.
import { apiUrl } from './client'
import { ApiError, parseErrorBody } from './errors'

async function failure(response: Response) {
  const { status, headers, body } = response
  const requestId = headers.get('X-Request-Id')
  const fallback = new ApiError(status, '', '', requestId ? { requestId } : {})
  if (status !== 500 || !body || requestId) {
    await body?.cancel().catch(() => {})
    return fallback
  }
  // Only the small standard error envelope is of interest, never arbitrary file bytes or server text.
  const reader = body.getReader()
  try {
    const data = new Uint8Array(16 * 1024)
    let offset = 0
    for (;;) {
      const { value, done } = await reader.read()
      if (done) break
      if (offset + value.length > data.length) return fallback
      data.set(value, offset)
      offset += value.length
    }
    const parsed = JSON.parse(new TextDecoder().decode(data.subarray(0, offset)))
    return parseErrorBody(status, parsed, '')
  } catch {
    return fallback
  } finally {
    await reader.cancel().catch(() => {})
  }
}

export async function collectedFileResponse(path: string, signal: AbortSignal): Promise<Response> {
  const url = apiUrl(path)
  if (
    new URL(url, window.location.origin).pathname !== url ||
    !/^\/environments\/[^/?#]+\/ops\/file-collect\/[^/?#]+\/targets\/[^/?#]+\/download$/.test(path)
  ) {
    throw new ApiError(404, '')
  }
  const response = await fetch(url, {
    method: 'GET',
    signal,
    credentials: 'same-origin',
    mode: 'same-origin',
    redirect: 'error',
    cache: 'no-store',
    headers: { Accept: 'application/octet-stream' },
  })
  if (!response.ok) throw await failure(response)
  return response
}
