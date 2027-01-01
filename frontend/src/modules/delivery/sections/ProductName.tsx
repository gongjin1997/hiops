import { Hint } from '@/kit'

/** 名称给人看，编码和交付目录、接口里的写法对得上。清单没有写名称时只写编码。 */
export function ProductName({ name, code }: { name?: string; code: string }) {
  if (!name || name === code) return <>{code}</>
  return (
    <span title={`${name} ${code}`}>
      {name} <Hint>{code}</Hint>
    </span>
  )
}
