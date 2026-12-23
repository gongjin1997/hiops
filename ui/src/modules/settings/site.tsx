import { zodResolver } from '@hookform/resolvers/zod'
import { useForm } from 'react-hook-form'
import { toast } from 'sonner'
import { z } from 'zod'
import { Combobox } from '@/components/common/combobox'
import { markField } from '@/components/common/form-dialog'
import { Button } from '@/components/ui/button'
import { Panel } from '@/components/ui/card'
import { Field, Form } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { errorMessage } from '@/lib/http'
import { loadSession } from '@/modules/auth/session'
import { useAuthStore } from '@/stores/auth'
import { settingsApi } from './api'

const usual = [
  'Asia/Shanghai',
  'Asia/Hong_Kong',
  'Asia/Singapore',
  'Asia/Tokyo',
  'Asia/Dubai',
  'Europe/London',
  'Europe/Berlin',
  'America/New_York',
  'America/Los_Angeles',
  'UTC',
]
/** 时区列表。浏览器给得出全部的就用全部（Chrome 99 才有），给不出就用常见的几个 */
function zones(now: string) {
  const all =
    (Intl as unknown as { supportedValuesOf?: (k: string) => string[] }).supportedValuesOf?.(
      'timeZone',
    ) ?? []
  return [...new Set([now, ...usual, ...all])].map((v) => ({ value: v, label: v }))
}

const schema = z.object({
  site: z.string().trim().max(50, '最多 50 个字'),
  timezone: z.string(),
})
type Values = z.infer<typeof schema>

export function Site() {
  const settings = useAuthStore((s) => s.me!.settings)
  const form = useForm<Values>({ resolver: zodResolver(schema), defaultValues: settings })
  const save = async (v: Values) => {
    try {
      await settingsApi.save(v)
      await loadSession(true)
      toast.success('已保存')
    } catch (e) {
      if (!markField(form, e)) toast.error(errorMessage(e))
    }
  }
  return (
    <Panel title="平台">
      <Form form={form} onSubmit={save} className="space-y-4">
        <Field<Values, 'site'>
          name="site"
          label="现场名称"
          description="显示在登录页和浏览器标签上，例如客户名"
        >
          {(f) => <Input {...f} />}
        </Field>
        <Field<Values, 'timezone'>
          name="timezone"
          label="时区"
          description="页面上的时间都按它显示"
        >
          {(f) => (
            <Combobox
              value={f.value}
              onChange={(v) => v && f.onChange(v)}
              options={zones(settings.timezone)}
            />
          )}
        </Field>
        <Button type="submit" loading={form.formState.isSubmitting}>
          保存设置
        </Button>
      </Form>
    </Panel>
  )
}
