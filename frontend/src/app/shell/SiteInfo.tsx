// 现场信息：名称和时区。页面上的时间都按现场时区显示，和浏览器所在时区不一致时要能查到依据。
import { CircleAlert, MapPin } from 'lucide-react'
import { useMemo } from 'react'
import { msg } from '@/i18n'
import { Button, DescriptionList, Popover, PopoverContent, PopoverTrigger } from '@/kit'
import { useBootstrapInfo } from '@/lib/auth'
import { describeSite } from './site'

const T = msg.shell.site

export function SiteInfo() {
  const { data, isPending, isError, isFetching, refetch } = useBootstrapInfo()
  const site = useMemo(
    () => describeSite(data?.site, isPending, isError),
    [data?.site, isPending, isError],
  )
  const label = [T.title, site.name, site.zone, site.stale && T.stale].filter(Boolean).join(' · ')
  const wrong = isError || site.invalid
  const Icon = wrong ? CircleAlert : MapPin
  return (
    <Popover>
      <PopoverTrigger
        aria-label={label}
        title={label}
        className="flex h-8 max-w-72 items-center gap-1.5 rounded-md px-2 text-13 text-shell-muted transition-colors hover:bg-shell-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 data-[state=open]:bg-shell-accent max-sm:hidden"
      >
        <Icon
          className={wrong ? 'size-4 shrink-0 text-destructive' : 'size-4 shrink-0'}
          aria-hidden
        />
        <span className="truncate max-xl:hidden">{site.name}</span>
        {site.zone && <span className="shrink-0 max-xl:hidden">{site.zone}</span>}
      </PopoverTrigger>
      <PopoverContent align="end" aria-label={T.title} className="w-80 space-y-3 text-sm">
        <DescriptionList
          columns={1}
          items={[
            { label: T.name, value: site.name },
            {
              label: T.zone,
              value: (
                <>
                  {site.zone || msg.common.empty}
                  {site.defaulted && (
                    <span className="block text-xs text-muted-foreground">{T.defaultZone}</span>
                  )}
                  {site.id && site.id !== site.zone && (
                    <span className="block text-xs text-muted-foreground">{site.id}</span>
                  )}
                </>
              ),
            },
            {
              label: T.browser,
              value: Intl.DateTimeFormat().resolvedOptions().timeZone || msg.common.empty,
            },
          ]}
        />
        {site.invalid && (
          <p role="status" className="text-13 text-destructive">
            {T.invalidHint}
          </p>
        )}
        {site.stale && (
          <p role="status" className="text-13 text-warning">
            {T.stale}
          </p>
        )}
        {!isPending && (isError || !data?.site) && (
          <Button variant="outline" size="sm" loading={isFetching} onClick={() => void refetch()}>
            {msg.common.retry}
          </Button>
        )}
        <p className="text-13 text-muted-foreground">{T.hint}</p>
      </PopoverContent>
    </Popover>
  )
}
