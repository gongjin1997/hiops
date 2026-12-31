// 环境成员分区的“级别说明”（页面设计「环境管理」，P6-15）：读 GET /system/permissions（每项带服务端判权用的最低级别），
// 只读抽屉列出每个级别能做什么。三级成员模型见 DESIGN.md「权限在界面上的表现」；目录接口要平台的 system.role:read，入口只给有这个权限的人。
import { useMemo, useState } from 'react'

import type { PermissionCatalogItem } from '@/api/schema'
import { hueOf } from '@/lib/kind'
import { labelOf } from '@/lib/status'
import { usePermissionCatalog } from '../api'
import L from './messages.json'
import { type Column, DataTable, FormDrawer, Hint, Mono, Segmented, Tag } from '@/kit'

type Level = keyof typeof L.levels
const LEVELS: Level[] = ['read', 'operate', 'manage', 'platform']
const rank = (level?: string) => {
  const i = LEVELS.indexOf(level as Level)
  return i < 0 ? LEVELS.length : i
}

const cols: Column<PermissionCatalogItem>[] = [
  { key: 'label', title: L.cols.label, render: (_, p) => p.label },
  { key: 'domain', title: L.cols.domain, width: 88, render: (_, p) => p.domain },
  {
    key: 'level',
    title: L.cols.level,
    width: 112,
    render: (_, p) => {
      const hue = hueOf('level', p.level)
      const label = labelOf(L.levels, p.level, 'admin.permissionLevel')
      return hue ? <Tag hue={hue}>{label}</Tag> : label
    },
  },
  {
    key: 'code',
    title: L.cols.code,
    width: 232,
    render: (_, p) => <Mono secondary>{p.code}</Mono>,
  },
]

export function LevelGuideDrawer({ onClose }: { onClose: () => void }) {
  const catalog = usePermissionCatalog(true)
  const [level, setLevel] = useState<Level | 'all'>('all')
  // 按级别从低到高排，同一级别保持目录顺序（目录按领域排好）
  const items = useMemo(
    () => [...(catalog.data?.items ?? [])].sort((a, b) => rank(a.level) - rank(b.level)),
    [catalog.data],
  )
  const rows = level === 'all' ? items : items.filter((p) => p.level === level)
  const count = (l: Level) => items.filter((p) => p.level === l).length
  return (
    <FormDrawer open readOnly size={720} title={L.title} onClose={onClose} onSubmit={onClose}>
      <div className="mb-4 flex flex-col items-start gap-4">
        <Hint>{L.rule}</Hint>
        <Segmented<Level | 'all'>
          aria-label={L.filter}
          value={level}
          onChange={setLevel}
          options={[
            { value: 'all', label: `${L.all} ${items.length}` },
            ...LEVELS.map((l) => ({ value: l, label: `${L.levels[l]} ${count(l)}` })),
          ]}
        />
      </div>
      <DataTable<PermissionCatalogItem>
        variant="inset"
        noFoot
        rowKey={(p) => p.code ?? ''}
        columns={cols}
        data={rows}
        query={catalog}
        empty={{ title: L.empty }}
        ariaLabel={L.title}
      />
    </FormDrawer>
  )
}
