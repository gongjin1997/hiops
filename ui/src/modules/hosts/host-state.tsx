import { StatusDot } from '@/components/ui/badge'
import { ago } from '@/lib/time'
import type { Host } from '@/types/api'

export const HostState = ({ host: h }: { host: Pick<Host, 'online' | 'lastSeen'> }) =>
  h.online ? (
    <StatusDot tone="success">在线</StatusDot>
  ) : (
    <StatusDot tone="danger">{h.lastSeen ? `离线，${ago(h.lastSeen)}` : '没连上过'}</StatusDot>
  )
