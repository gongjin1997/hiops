import type { ReactNode } from 'react'
import { Toaster } from '@/components/ui/sonner'
import { TooltipProvider } from '@/components/ui/tooltip'
import { ConfirmProvider } from '@/kit'

/** 测试里包在页面外面的公共部分：和 src/app/App.tsx 一致，只少了路由和查询客户端。 */
export function TestShell({ children }: { children?: ReactNode }) {
  return (
    <TooltipProvider delayDuration={0}>
      <ConfirmProvider>{children}</ConfirmProvider>
      <Toaster />
    </TooltipProvider>
  )
}
