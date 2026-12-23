import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { ConfirmHost } from '@/components/common/confirm'
import { Toaster } from '@/components/ui/sonner'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useEffect } from 'react'
import { queryClient } from '@/lib/query'
import { applyTheme, watchSystemTheme } from '@/lib/theme'
import { usePreferences } from '@/stores/preferences'
import { router } from './router'

/** 把偏好里的外观设置同步到页面；跟随系统时监听系统切换 */
function ThemeSync() {
  const theme = usePreferences((s) => s.theme)
  useEffect(() => {
    applyTheme(theme)
    if (theme !== 'system') return
    return watchSystemTheme(() => applyTheme('system'))
  }, [theme])
  return null
}

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <TooltipProvider delayDuration={300}>
        <ThemeSync />
        <RouterProvider router={router} />
        <ConfirmHost />
        <Toaster />
      </TooltipProvider>
    </QueryClientProvider>
  )
}
