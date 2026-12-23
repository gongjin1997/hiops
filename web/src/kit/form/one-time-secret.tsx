import { Download } from 'lucide-react'
import * as React from 'react'
import { Input } from '@/components/ui/input'
import { msg } from '@/i18n'
import { CopyButton } from '../display/text'
import { IconButton } from '../display/icon-button'
import { Notice } from '../feedback/notice'

/**
 * 一次性凭证：主机接入凭证、节点密钥、临时密码只在签发的那一次显示。
 * 不写进地址、本机存储、日志和错误上报；离开页面时随组件一起清掉。
 */
export function OneTimeSecret({
  secret,
  warning,
  expiresAt,
  filename,
  command,
}: {
  secret: string
  /** 只显示一次、多久内有效、丢了怎么办 */
  warning: React.ReactNode
  /** 到期时间（毫秒）；到期后清空并显示“已过期” */
  expiresAt?: number
  /** 下载时的文件名；不给则不提供下载 */
  filename?: string
  /** 在目标机执行的命令（用文件路径引用凭证） */
  command?: React.ReactNode
}) {
  const [now, setNow] = React.useState(() => Date.now())
  React.useEffect(() => {
    if (!expiresAt) return
    const t = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(t)
  }, [expiresAt])
  const left = expiresAt ? Math.max(0, Math.floor((expiresAt - now) / 1000)) : null
  const expired = left === 0
  const two = (n: number) => String(n).padStart(2, '0')
  const download = () => {
    const url = URL.createObjectURL(new Blob([secret], { type: 'text/plain' }))
    const a = document.createElement('a')
    a.href = url
    a.download = filename ?? 'secret.txt'
    a.click()
    URL.revokeObjectURL(url)
  }
  return (
    <div className="flex flex-col gap-3">
      <Notice type="warning">{warning}</Notice>
      <Input
        readOnly
        className="pr-28 font-mono"
        aria-label={msg.common.oneTimeSecret}
        value={expired ? msg.common.expired : secret}
        disabled={expired}
        onFocus={(e) => e.target.select()}
        trailing={
          expired ? undefined : (
            <span className="flex items-center gap-1">
              {left !== null && (
                <span className="text-13 tabular-nums text-muted-foreground" aria-live="off">
                  {two(Math.floor(left / 60))}:{two(left % 60)}
                </span>
              )}
              <CopyButton value={secret} />
              {filename && (
                <IconButton
                  size="sm"
                  label={msg.common.download}
                  icon={<Download aria-hidden />}
                  onClick={download}
                />
              )}
            </span>
          )
        }
      />
      {command && !expired && <div>{command}</div>}
    </div>
  )
}
