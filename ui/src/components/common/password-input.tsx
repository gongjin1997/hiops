import { Eye, EyeOff } from 'lucide-react'
import * as React from 'react'
import { Input } from '@/components/ui/input'

/** 密码框：右边的眼睛可以看输入了什么，大写锁定开着时提醒 */
export const PasswordInput = React.forwardRef<
  HTMLInputElement,
  Omit<React.ComponentPropsWithoutRef<typeof Input>, 'type' | 'trailing'>
>((props, ref) => {
  const [show, setShow] = React.useState(false)
  const [caps, setCaps] = React.useState(false)
  return (
    <div>
      <Input
        {...props}
        ref={ref}
        type={show ? 'text' : 'password'}
        spellCheck={false}
        onKeyUp={(e) => setCaps(e.getModifierState('CapsLock'))}
        onBlur={(e) => {
          setCaps(false)
          props.onBlur?.(e)
        }}
        trailing={
          <button
            type="button"
            className="flex size-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
            aria-label={show ? '隐藏密码' : '显示密码'}
            aria-pressed={show}
            onClick={() => setShow((s) => !s)}
          >
            {show ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
          </button>
        }
      />
      {caps && (
        <p role="status" className="mt-1 text-xs text-warning">
          大写锁定已开启
        </p>
      )}
    </div>
  )
})
PasswordInput.displayName = 'PasswordInput'
