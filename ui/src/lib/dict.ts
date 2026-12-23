/**
 * 字典（枚举）定义：一处定义，下拉选项、筛选项、状态标签、导入导出的文字转换都从这里取。
 *
 *   export const hostStatus = defineDict([
 *     { value: 'running', label: '运行中', tone: 'success' },
 *     { value: 'stopped', label: '已停止', tone: 'neutral' },
 *   ])
 *   hostStatus.label('running') // 运行中
 *   hostStatus.options          // 给 Select / 筛选用
 */
export type Tone = 'neutral' | 'primary' | 'success' | 'warning' | 'danger' | 'info'

export interface DictItem<V extends string | number = string> {
  value: V
  label: string
  tone?: Tone
  description?: string
  disabled?: boolean
}

export function defineDict<const V extends string | number>(items: ReadonlyArray<DictItem<V>>) {
  const map = new Map<V, DictItem<V>>(items.map((i) => [i.value, i]))
  const byLabel = new Map<string, V>(items.map((i) => [i.label, i.value]))
  return {
    items,
    options: items.map((i) => ({ value: i.value, label: i.label, disabled: i.disabled })),
    values: items.map((i) => i.value) as V[],
    get: (v: V | null | undefined) => (v === null || v === undefined ? undefined : map.get(v)),
    label: (v: V | null | undefined, fallback = '-') =>
      v === null || v === undefined ? fallback : (map.get(v)?.label ?? String(v)),
    tone: (v: V | null | undefined): Tone =>
      v === null || v === undefined ? 'neutral' : (map.get(v)?.tone ?? 'neutral'),
    /** 由文字反查值，导入 Excel 时用 */
    fromLabel: (label: string) => byLabel.get(label.trim()),
  }
}

export type Dict<V extends string | number = string> = ReturnType<typeof defineDict<V>>
