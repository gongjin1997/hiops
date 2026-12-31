import { Toaster as Sonner } from 'sonner'
import { msg } from '@/i18n'

/** 全局消息提示容器，用法：import { toast } from 'sonner'; toast.success('已保存') */
export function Toaster() {
  return (
    <Sonner
      position="top-center"
      closeButton={false}
      containerAriaLabel={msg.common.toastRegion}
      duration={3000}
      toastOptions={{
        classNames: {
          toast:
            'group !rounded-lg !border !border-border !bg-popover !text-foreground !shadow-pop !text-sm !font-sans data-[removed=true]:pointer-events-none',
          description: '!text-muted-foreground',
          actionButton: '!bg-primary !text-primary-foreground hover:!bg-primary-hover',
          cancelButton: '!bg-fill !text-foreground hover:!bg-fill-hover',
          success: '[&_[data-icon]]:!text-success',
          error: '[&_[data-icon]]:!text-destructive',
          warning: '[&_[data-icon]]:!text-warning',
          info: '[&_[data-icon]]:!text-info',
        },
      }}
    />
  )
}
