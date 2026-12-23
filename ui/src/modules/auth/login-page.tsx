import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { useNavigate, useSearch } from '@tanstack/react-router'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { z } from 'zod'
import { LogoMark } from '@/components/common/brand'
import { PasswordInput } from '@/components/common/password-input'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Field, Form } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { appConfig } from '@/config/app'
import { useDocumentTitle } from '@/hooks/use-document-title'
import { errorMessage } from '@/lib/http'
import { queryClient } from '@/lib/query'
import { authApi } from './api'
import { PasswordForm } from './password-form'
import { loadSession } from './session'
import { LoginStage } from './stage/LoginStage'

const schema = z.object({
  username: z.string().trim().min(1, '请输入用户名'),
  password: z.string().min(1, '请输入密码'),
})
type Values = z.infer<typeof schema>

/** 登录后回到原来的页面，只认本站的地址 */
export const backTo = (raw?: string): string =>
  raw && /^\/(?![/\\])/.test(raw) && !raw.startsWith(appConfig.loginPath) ? raw : appConfig.homePath

/** 登录和第一次改密码。宽屏左边是动画，右边是表单；窄屏只有表单 */
export function LoginPage() {
  useDocumentTitle('登录')
  const navigate = useNavigate()
  const { redirect } = useSearch({ strict: false }) as { redirect?: string }
  const meta = useQuery({ queryKey: ['meta'], queryFn: ({ signal }) => authApi.meta(signal) }).data
  const [error, setError] = useState('')
  // 第一次登录后直接带到改密码那一步，不用再输一遍，只在内存里
  const [first, setFirst] = useState<Values | null>(null)
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { username: '', password: '' },
  })

  const enter = async () => {
    queryClient.clear()
    await loadSession(true)
    await navigate({ to: backTo(redirect), replace: true })
  }
  const login = async (v: Values) => {
    setError('')
    try {
      const user = await authApi.login(v)
      if (user.mustChange) setFirst(v)
      else await enter()
    } catch (e) {
      setError(errorMessage(e))
    }
  }

  return (
    <main className="min-h-screen bg-background lg:grid lg:grid-cols-[minmax(0,1fr)_clamp(30rem,36vw,36rem)]">
      <LoginStage />
      <div className="flex min-h-screen flex-col items-center justify-center px-4 py-12 lg:border-l lg:bg-card lg:px-12">
        <div className="w-full max-w-[400px]">
          <LogoMark size={48} />
          <h1 className="mt-3 text-2xl font-semibold">{appConfig.title}</h1>
          <p className="mt-1 text-sm text-muted-foreground">{meta?.site || '汉得基础架构中心'}</p>
          <div className="mt-8">
            {first ? (
              <>
                <h2 className="text-lg font-semibold">设置新密码</h2>
                <p className="mb-5 mt-1 text-sm text-muted-foreground">
                  <b className="font-medium text-foreground">{first.username}</b>{' '}
                  现在用的是初始密码，改掉以后才能进入平台。
                </p>
                <PasswordForm
                  old={first.password}
                  oldLabel="初始密码"
                  submitText="保存并进入"
                  onDone={enter}
                />
              </>
            ) : (
              <>
                {error ? (
                  <Alert tone="danger" className="mb-5">
                    {error}
                  </Alert>
                ) : (
                  meta?.passwordFile && (
                    <Alert className="mb-5">
                      第一次使用：用户名 <b className="font-medium">admin</b>
                      ，初始密码在平台服务器的{' '}
                      <span className="break-all font-mono text-code">
                        {meta.passwordFile}
                      </span>{' '}
                      里。
                    </Alert>
                  )
                )}
                <Form form={form} onSubmit={login} className="space-y-4">
                  <Field<Values, 'username'> name="username" label="用户名">
                    {(f) => (
                      <Input
                        {...f}
                        autoComplete="username"
                        autoCapitalize="off"
                        spellCheck={false}
                        autoFocus
                        className="h-10"
                      />
                    )}
                  </Field>
                  <Field<Values, 'password'> name="password" label="密码">
                    {(f) => (
                      <PasswordInput {...f} autoComplete="current-password" className="h-10" />
                    )}
                  </Field>
                  <Button
                    type="submit"
                    size="lg"
                    className="!mt-6 w-full"
                    loading={form.formState.isSubmitting}
                  >
                    登录
                  </Button>
                </Form>
              </>
            )}
          </div>
        </div>
      </div>
    </main>
  )
}
