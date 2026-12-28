// 归到哪里：业务节点、区域、安全域三个下拉框。登记主机、区域规则和批量归类共用。
import { msg } from '@/i18n'
import { Form, type Rule, Select } from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useMasterData } from '@/lib/query/config'
import { useTopology } from './api'
import { regionPlaces, topologyPlaces, zonePlaces } from './places'

const P = msg.assets.places

export interface PlaceValues {
  topologyNodeId?: string
  regionId?: string
  securityZoneId?: string
}

/** 批量归类时“清空”的值。空串不行：下拉框里空串就是没选。 */
export const CLEAR = ' clear'

export function PlaceFields({
  env,
  placeholder,
  clear,
  help,
  rules,
}: {
  env: string
  /** 没选时写什么 */
  placeholder: { node: string; place: string }
  /** 多给一个“清空”的选项 */
  clear?: { node: string; place: string }
  help?: string
  rules?: Rule[]
}) {
  const form = Form.useFormInstance<PlaceValues>()
  const region = Form.useWatch('regionId', form)
  const master = useMasterData(env, usePermissions(env).has('config.item:read'))
  const topology = useTopology(env)
  const zones = zonePlaces(master.data, region === CLEAR ? undefined : region)
  const withClear = (label: string | undefined, options: { value: string; label: string }[]) =>
    label ? [{ value: CLEAR, label }, ...options] : options
  return (
    <>
      <Form.Item name="topologyNodeId" label={P.node}>
        <Select
          clearable
          searchable
          placeholder={placeholder.node}
          options={withClear(clear?.node, topologyPlaces(topology.data))}
        />
      </Form.Item>
      <Form.Item
        name="regionId"
        label={P.region}
        extra={help}
        rules={rules}
        dependencies={['topologyNodeId', 'securityZoneId']}
      >
        <Select
          clearable
          searchable
          placeholder={placeholder.place}
          options={withClear(clear?.place, regionPlaces(master.data))}
          // 换了区域，原来的安全域就不在里面了
          onChange={(next) => {
            const zone = form.getFieldValue('securityZoneId')
            if (
              next &&
              zone &&
              !zonePlaces(master.data, String(next)).some((z) => z.value === zone)
            )
              form.setFieldValue('securityZoneId', undefined)
          }}
        />
      </Form.Item>
      <Form.Item name="securityZoneId" label={P.zone}>
        <Select
          clearable
          searchable
          placeholder={placeholder.place}
          options={withClear(clear?.place, zones)}
        />
      </Form.Item>
    </>
  )
}
