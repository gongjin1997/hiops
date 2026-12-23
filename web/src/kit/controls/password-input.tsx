import { Eye, EyeOff } from 'lucide-react'
import * as React from 'react'
import { Input, type InputProps } from '@/components/ui/input'
import { msg } from '@/i18n'

export interface PasswordInputProps extends Omit<InputProps, 'type' | 'trailing' | 'clearable'> {
  /** 是否带“显示密码”的眼睛按钮，默认带 */
  toggle?: boolean
}

/** 密码、令牌这类要遮住的输入：默认遮住，右侧眼睛按钮切换显示。 */
export const PasswordInput = React.forwardRef<HTMLInputElement, PasswordInputProps>(
  ({ toggle = true, ...props }, ref) => {
    const [shown, setShown] = React.useState(false)
    const label = shown ? msg.common.hidePassword : msg.common.showPassword
    return (
      <Input
        {...props}
        ref={ref}
        type={shown ? 'text' : 'password'}
        trailing={
          toggle ? (
            <button
              type="button"
              aria-label={label}
              title={label}
              aria-pressed={shown}
              className="flex size-7 items-center justify-center rounded hover:bg-accent hover:text-foreground"
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => setShown((v) => !v)}
            >
              {shown ? <EyeOff aria-hidden /> : <Eye aria-hidden />}
            </button>
          ) : undefined
        }
      />
    )
  },
)
PasswordInput.displayName = 'PasswordInput'
