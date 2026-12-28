// 批量归类：把勾选的主机放到同一个业务节点、区域或安全域。只改选了的那几项。
import { msg } from '@/i18n'
import { Form, FormEditor } from '@/kit'
import { assetKeys, assignHosts, type Host } from '../api'
import { CLEAR, PlaceFields, type PlaceValues } from '../PlaceFields'

const T = msg.assets.hosts.assign

export function AssignModal({
  env,
  hosts,
  onClose,
  onDone,
}: {
  env: string
  hosts: Host[]
  onClose: () => void
  onDone: () => void
}) {
  const [form] = Form.useForm<PlaceValues>()
  const chosen = (values: PlaceValues) => Object.entries(values).filter(([, value]) => value)
  return (
    <FormEditor
      as="modal"
      title={T.title(hosts.length)}
      submitText={T.action}
      form={form}
      initial={{}}
      save={(values) =>
        assignHosts(
          env,
          hosts.map((h) => h.id),
          Object.fromEntries(chosen(values).map(([key, v]) => [key, v === CLEAR ? '' : v])),
        )
      }
      saved={(r) => T.done(r.changed)}
      invalidate={[assetKeys.all(env)]}
      onSaved={onDone}
      onClose={onClose}
    >
      <p className="mb-4 text-13 text-muted-foreground">
        {T.intro(msg.assets.hosts.names(hosts.map((h) => h.hostName)))}
      </p>
      <PlaceFields
        env={env}
        placeholder={{ node: T.keep, place: T.keep }}
        clear={{ node: T.clearNode, place: T.auto }}
        rules={[
          {
            validator: () =>
              chosen(form.getFieldsValue()).length
                ? Promise.resolve()
                : Promise.reject(new Error(T.nothing)),
          },
        ]}
      />
    </FormEditor>
  )
}
