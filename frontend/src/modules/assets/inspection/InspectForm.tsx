// 开始巡检：选主机，要不要顺便核对一个文件。
import { Play } from 'lucide-react'
import type { InspectFile } from '@/api/schema'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { msg } from '@/i18n'
import {
  AsideSection,
  Button,
  Checkbox,
  DescriptionList,
  Form,
  FormEditor,
  FormPage,
  Hint,
  Input,
  Segmented,
} from '@/kit'
import { labelOptions } from '@/lib/status'
import { useHosts, type Host } from '@/lib/query/hosts'

const I = msg.assets.nodes.inspection
const F = I.form

interface Values {
  scope: keyof typeof F.scopes
  hostIds: string[]
  withFile: boolean
  path: string
  sha256: string
}

/** 和服务端同一条规则：规整过的绝对路径。 */
const plainPath = (path: string) =>
  /^(\/[^/\\\p{Cc}]+)+$/u.test(path) && !/\/\.{1,2}(\/|$)/.test(path) && path.length <= 1024

/** sha256sum 给的是 64 位摘要，从别处复制来的常带 sha256: 前缀，都收。 */
const digestOf = (text: string) =>
  text
    .trim()
    .toLowerCase()
    .replace(/^sha256:/, '')

/** 填的东西和点了以后查哪些主机。第一次在页面上直接填，查过以后重新巡检在弹窗里填，两处是同一套。 */
function useInspect(env: string, onStart: (hosts: Host[], file?: InspectFile) => void) {
  const [form] = Form.useForm<Values>()
  const hosts = useHosts(env)
  const usable = (hosts.data ?? []).filter((h) => h.lifecycleStatus !== 'retired')
  const withFile = Form.useWatch('withFile', form)
  const scope = Form.useWatch('scope', form)
  const begin = (v: Values) =>
    onStart(
      v.scope === 'all' ? usable : usable.filter((h) => v.hostIds.includes(h.id)),
      v.withFile ? { path: v.path.trim(), sha256: digestOf(v.sha256) } : undefined,
    )
  const fields = (
    <>
      <Form.Item
        name="scope"
        label={F.scope}
        extra={scope !== 'chosen' && hosts.data && F.total(usable.length)}
        rules={[
          {
            validator: (_, v) =>
              v === 'chosen' || usable.length
                ? Promise.resolve()
                : Promise.reject(new Error(hosts.data ? F.none : F.unread)),
          },
        ]}
      >
        <Segmented block options={labelOptions(F.scopes)} />
      </Form.Item>
      {scope === 'chosen' && (
        <Form.Item
          name="hostIds"
          label={F.hosts}
          rules={[{ required: true, type: 'array', min: 1, message: F.hostsNone }]}
        >
          <HostPicker env={env} />
        </Form.Item>
      )}
      <Form.Item name="withFile" valuePropName="checked" extra={F.fileHint}>
        <Checkbox>{F.withFile}</Checkbox>
      </Form.Item>
      {withFile && (
        <>
          <Form.Item
            name="path"
            label={F.path}
            rules={[
              {
                required: true,
                validator: (_, v = '') =>
                  plainPath(v.trim()) ? Promise.resolve() : Promise.reject(new Error(F.pathError)),
              },
            ]}
          >
            <Input placeholder="/etc/app/app.conf" />
          </Form.Item>
          <Form.Item
            name="sha256"
            label={F.sha}
            extra={F.shaHelp}
            rules={[
              {
                required: true,
                validator: (_, v = '') =>
                  /^[0-9a-f]{64}$/.test(digestOf(v))
                    ? Promise.resolve()
                    : Promise.reject(new Error(F.shaError)),
              },
            ]}
          >
            <Input />
          </Form.Item>
        </>
      )}
      <Hint>{F.batches}</Hint>
    </>
  )
  return { form, begin, fields }
}

const INITIAL: Partial<Values> = { scope: 'all', hostIds: [], withFile: false }

/** 重新巡检：结果还在页面上，换条件在弹窗里填。 */
export function InspectForm({
  env,
  onClose,
  onStart,
}: {
  env: string
  onClose: () => void
  onStart: (hosts: Host[], file?: InspectFile) => void
}) {
  const { form, begin, fields } = useInspect(env, onStart)
  return (
    <FormEditor
      as="modal"
      title={I.again}
      submitText={I.start}
      form={form}
      initial={INITIAL}
      save={async (v: Values) => begin(v)}
      onClose={onClose}
    >
      {fields}
    </FormEditor>
  )
}

/** 还没查过：条件直接摆在页面上，右边写每种结果怎么办，不先给一页空白。 */
export function InspectStart({
  env,
  onStart,
}: {
  env: string
  onStart: (hosts: Host[], file?: InspectFile) => void
}) {
  const { form, begin, fields } = useInspect(env, onStart)
  return (
    <FormPage
      actions={
        <Button onClick={() => form.submit()}>
          <Play aria-hidden />
          {I.start}
        </Button>
      }
      aside={
        <AsideSection title={I.guide}>
          <DescriptionList
            columns={1}
            items={[
              { label: I.groups.offline, value: I.tips.offline },
              { label: I.unregistered, value: I.tips.none },
              { label: I.disabled, value: I.tips.disabled },
              { label: I.groups.file, value: I.tips.file },
            ]}
          />
          <Hint>{I.keep}</Hint>
        </AsideSection>
      }
    >
      <Hint>{I.intro}</Hint>
      <Form form={form} initialValues={INITIAL as Values} onFinish={begin}>
        {fields}
      </Form>
    </FormPage>
  )
}
