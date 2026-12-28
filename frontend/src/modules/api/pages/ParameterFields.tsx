import { Form, type FormInstance, IconButton, Input, Select } from '@/kit'
import { Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import type { GatewayParameter } from '../api'
import M from '../gatewayMessages.json'
import s from '../api.module.css'

const labels = msg.api.rules.form
const locations = Object.entries(M.locations).map(([value, label]) => ({ value, label }))

export function ParameterFields({ index, remove }: { index: number; remove: () => void }) {
  const form = Form.useFormInstance<{ parameters: GatewayParameter[] }>()
  const reset = (type: string) => {
    const next = {
      type,
      targetIn: type === 'static' ? 'query' : type,
      target: '',
      ...(type === 'static' ? { value: '' } : { source: '' }),
    }
    form.setFieldValue(['parameters', index], next)
  }
  return (
    <div className={s.paramRow} role="group" aria-label={M.row.replace('{n}', String(index + 1))}>
      <Form.Item name={[index, 'type']} label={labels.paramType}>
        <Select
          options={Object.entries(labels.paramTypes).map(([value, label]) => ({ value, label }))}
          onChange={reset}
        />
      </Form.Item>
      <Form.Item noStyle shouldUpdate>
        {({ getFieldValue }: FormInstance) => {
          return getFieldValue(['parameters', index, 'type']) === 'static' ? (
            <Form.Item name={[index, 'value']} label={labels.paramValue}>
              <Input spellCheck={false} />
            </Form.Item>
          ) : (
            <Form.Item name={[index, 'source']} label={labels.paramSource}>
              <Input spellCheck={false} />
            </Form.Item>
          )
        }}
      </Form.Item>
      <Form.Item name={[index, 'targetIn']} label={M.targetLocation}>
        <Select options={locations} />
      </Form.Item>
      <Form.Item name={[index, 'target']} label={labels.paramTarget}>
        <Input spellCheck={false} />
      </Form.Item>
      <IconButton
        danger
        icon={<Trash2 />}
        onClick={remove}
        label={M.remove.replace('{n}', String(index + 1))}
      />
    </div>
  )
}
