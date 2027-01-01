// Single-part browser fixture. Transfer-level tests also cover multiple
// parts and resuming a server-confirmed offset over an unreliable link.
export function uploadResponse(path: string, init?: RequestInit) {
  const reply = { id: 'upload-1', chunkBytes: 4194304 }
  if (init?.method === 'POST' && path.endsWith('/uploads')) {
    const { sizeBytes, sha256 } = JSON.parse(String(init.body))
    if (!/^[a-f0-9]{64}$/.test(sha256) || !/^\d+$/.test(sizeBytes))
      throw new Error('invalid upload metadata')
    return Response.json({ ...reply, ready: sizeBytes === '0', receivedBytes: '0' })
  }
  if (init?.method === 'PUT' && path.includes('/uploads/upload-1/parts/0/')) {
    if (!(init.body instanceof Blob) || init.body.type !== 'application/octet-stream')
      throw new Error('invalid upload part')
    return Response.json({ ...reply, ready: true, receivedBytes: String(init.body.size) })
  }
}
