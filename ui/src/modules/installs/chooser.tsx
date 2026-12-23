import { Link } from '@tanstack/react-router'
import { useState } from 'react'
import { EmptyState, NoResults } from '@/components/common/states'
import { SearchInput } from '@/components/common/search-input'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import type { Package } from '@/types/api'
import { packageKinds } from '@/types/dict'

/** 选装什么：基础环境在前，产品在后。每个软件只列最新的版本 */
export function Chooser({ packages }: { packages: Package[] }) {
  const [search, setSearch] = useState('')
  const word = search.trim().toLowerCase()
  const latest = packages.filter((p, i) => packages.findIndex((q) => q.name === p.name) === i)
  const shown = latest.filter((p) =>
    [p.name, p.spec.title, p.spec.description].some((v) => v.toLowerCase().includes(word)),
  )
  if (!latest.length)
    return (
      <Card className="flex items-center justify-center">
        <EmptyState
          title="安装包库是空的"
          description="先上传安装包，或者放入示例包。"
          action={
            <Button asChild>
              <Link to="/packages">去安装包库</Link>
            </Button>
          }
        />
      </Card>
    )
  return (
    <Card className="flex min-h-0 flex-col">
      <div className="border-b px-3 py-3">
        <SearchInput value={search} placeholder="搜软件" onSearch={setSearch} />
      </div>
      <div className="min-h-0 flex-1 space-y-8 overflow-y-auto p-5">
        {packageKinds.items.map(({ value: kind, label }) => {
          const list = shown.filter((p) => p.spec.kind === kind)
          return (
            list.length > 0 && (
              <section key={kind}>
                <h2 className="mb-3 text-15 font-semibold">{label}</h2>
                <div className="grid gap-4 [grid-template-columns:repeat(auto-fill,minmax(280px,1fr))]">
                  {list.map((p) => (
                    <Link
                      key={p.name}
                      to="/installs/new"
                      search={{ package: p.name }}
                      className="flex flex-col gap-1.5 rounded-lg border p-4 transition-colors hover:border-border-strong hover:bg-accent/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
                    >
                      <span className="flex items-baseline justify-between gap-3">
                        <span className="truncate text-15 font-semibold">{p.spec.title}</span>
                        <span className="shrink-0 text-13 tabular-nums text-muted-foreground">
                          {p.version}
                        </span>
                      </span>
                      <span className="line-clamp-2 text-sm leading-6 text-muted-foreground">
                        {p.spec.description || p.name}
                      </span>
                    </Link>
                  ))}
                </div>
              </section>
            )
          )
        })}
        {!shown.length && <NoResults onReset={() => setSearch('')} />}
      </div>
    </Card>
  )
}
