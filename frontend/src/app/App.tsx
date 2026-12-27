// 全局 Provider：服务端状态、确认框、提示条、悬停提示。
import { QueryClientProvider } from '@tanstack/react-query'
import dayjs from 'dayjs'
import 'dayjs/locale/zh-cn'
import { Toaster } from '@/components/ui/sonner'
import { TooltipProvider } from '@/components/ui/tooltip'
import { ConfirmProvider } from '@/kit'
import { appQueryClient } from '@/lib/query'
import { RouterProvider } from '@/lib/router'
import { router } from './router'

dayjs.locale('zh-cn')

export function App() {
  return (
    <QueryClientProvider client={appQueryClient}>
      <TooltipProvider>
        <ConfirmProvider>
          <RouterProvider router={router} />
        </ConfirmProvider>
        <Toaster />
      </TooltipProvider>
    </QueryClientProvider>
  )
}
