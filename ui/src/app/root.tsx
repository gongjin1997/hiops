import { Outlet, useRouter, type ErrorComponentProps } from '@tanstack/react-router'
import { Result } from '@/components/common/result'
import { RouteProgress } from '@/components/common/route-progress'
import { Button } from '@/components/ui/button'
import { isApiError } from '@/lib/http'

export function RootComponent() {
  return (
    <>
      <RouteProgress />
      <Outlet />
    </>
  )
}

export function RootNotFound() {
  // 整页显示：上下居中，略偏上一点，视觉上更稳
  return <Result status={404} className="min-h-screen pb-[12vh]" />
}

/** 平台说的原因照着显示；程序自己的错是英文的，只留在控制台里 */
export function PageError({ error, reset }: ErrorComponentProps) {
  const router = useRouter()
  return (
    <Result
      status={500}
      description={isApiError(error) ? error.message : undefined}
      extra={
        <Button
          onClick={() => {
            reset()
            void router.invalidate()
          }}
        >
          重试
        </Button>
      }
    />
  )
}

export const RootError = (props: ErrorComponentProps) => (
  <div className="flex min-h-screen flex-col pb-[12vh]">
    <PageError {...props} />
  </div>
)
