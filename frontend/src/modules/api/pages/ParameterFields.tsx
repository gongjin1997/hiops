import { Button, Form, type FormInstance, Input, Select } from '@/kit'
import { Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import type { GatewayParameter } from '../api'
import M from '../gatewayMessages.json'
import { parameterTypes } from '../parameterTypes'
import s from '../api.module.css'

const labels = msg.api.rules.form
const locations = Object.entries(M.locations).map(([value, label]) => ({ value, label }))

export function ParameterFields({ index, remove }: { index: number; remove: () => void }) {
  const form = Form.useFormInstance<{ parameters: GatewayParameter[] }>()
  const reset = (type: string) => {
    const next =
      type === 'static' || type === 'config'
        ? { type, target: 'parameter', name: '', value: '' }
        : type === 'mapping'
          ? { type, source: 'parameter', target: 'parameter', name: '', value: '' }
          : { type, source: '', target: '' }
    form.setFieldValue(['parameters', index], next)
  }
  return (
    <div className={s.paramRow} role="group" aria-label={M.row.replace('{n}', String(index + 1))}>
      <Form.Item name={[index, 'type']} label={labels.paramType}>
        <Select
          options={Object.entries(parameterTypes).map(([value, label]) => ({ value, label }))}
          onChange={reset}
        />
      </Form.Item>
      <Form.Item noStyle shouldUpdate>
        {({ getFieldValue }: FormInstance) => {
          const type = getFieldValue(['parameters', index, 'type'])
          const mapping = type === 'mapping'
          if (!mapping && type !== 'config' && type !== 'static')
            return (
              <>
                <Form.Item name={[index, 'source']} label={labels.paramSource}>
                  <Input spellCheck={false} />
                </Form.Item>
                <Form.Item name={[index, 'target']} label={labels.paramTarget}>
                  <Input spellCheck={false} />
                </Form.Item>
              </>
            )
          return (
            <>
              {mapping && (
                <Form.Item name={[index, 'source']} label={M.sourceLocation}>
                  <Select options={locations} />
                </Form.Item>
              )}
              <Form.Item name={[index, 'target']} label={M.targetLocation}>
                <Select options={locations} />
              </Form.Item>
              <Form.Item
                name={[index, 'name']}
                label={mapping ? labels.paramSource : M.parameterName}
              >
                <Input spellCheck={false} />
              </Form.Item>
              <Form.Item
                name={[index, 'value']}
                label={mapping ? labels.paramTarget : labels.paramValue}
              >
                <Input spellCheck={false} />
              </Form.Item>
            </>
          )
        }}
      </Form.Item>
      <Form.Item name={[index, 'desc']} hidden>
        <Input />
      </Form.Item>
      <Button
        variant="ghost"
        size="icon-sm"
        className="text-destructive hover:text-destructive"
        onClick={remove}
        aria-label={M.remove.replace('{n}', String(index + 1))}
      >
        <Trash2 aria-hidden />
      </Button>
    </div>
  )
}
