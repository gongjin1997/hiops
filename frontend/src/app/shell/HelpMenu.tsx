// 帮助：使用手册在新标签页打开；快捷键、改名对照、版本信息是对话框，关闭后焦点回到帮助按钮。
import { useRef, useState } from 'react'
import { CircleHelp } from 'lucide-react'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Kbd } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { DescriptionList, IconButton, Modal, Time } from '@/kit'
import { useBootstrapInfo } from '@/lib/auth'
import { orEmpty } from '@/lib/format'
import { NAV } from '../nav'

const H = msg.shell.header
type Dialog = 'shortcuts' | 'about' | 'whatsNew'

export function HelpMenu() {
  const [dialog, setDialog] = useState<Dialog | null>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const opening = useRef(false)
  const open = (kind: Dialog) => {
    opening.current = true
    setDialog(kind)
  }
  const close = () => {
    opening.current = false
    setDialog(null)
    // 对话框是从菜单里打开的，菜单项已经不在了，焦点还给帮助按钮
    window.setTimeout(() => trigger.current?.focus({ preventScroll: true }), 0)
  }
  return (
    <>
      <DropdownMenu modal={false}>
        <DropdownMenuTrigger asChild>
          <IconButton ref={trigger} label={H.help} icon={<CircleHelp aria-hidden />} />
        </DropdownMenuTrigger>
        <DropdownMenuContent
          align="end"
          className="w-44"
          onCloseAutoFocus={(e) => opening.current && e.preventDefault()}
        >
          <DropdownMenuItem asChild>
            <a href="/console/help" target="_blank" rel="noopener noreferrer">
              {H.manual}
            </a>
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => open('shortcuts')}>{H.shortcuts}</DropdownMenuItem>
          <DropdownMenuItem onSelect={() => open('whatsNew')}>{H.whatsNew}</DropdownMenuItem>
          <DropdownMenuSeparator />
          <DropdownMenuItem onSelect={() => open('about')}>{H.about}</DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <Modal
        open={dialog === 'shortcuts'}
        title={msg.shell.shortcuts.title}
        onClose={close}
        width={520}
      >
        <dl className="divide-y text-sm">
          {msg.shell.shortcuts.items.map(([keys, does]) => (
            <div key={keys} className="flex items-center gap-4 py-2.5">
              <dt className="w-40 shrink-0">
                <Kbd>{keys}</Kbd>
              </dt>
              <dd>{does}</dd>
            </div>
          ))}
        </dl>
      </Modal>
      <Modal
        open={dialog === 'whatsNew'}
        title={msg.shell.whatsNew.title}
        description={msg.shell.whatsNew.intro}
        onClose={close}
        width={800}
      >
        <div className="grid gap-x-8 gap-y-5 pt-2 sm:grid-cols-3">
          {NAV.filter((g) => g.children || g.aliases?.length).map((g) => (
            <div key={g.key}>
              <div className="text-sm font-medium">{g.label}</div>
              <ul className="mt-1.5 space-y-1 text-13 text-muted-foreground">
                {(g.children ?? []).map((c) => (
                  <li key={c.key}>
                    {c.label}
                    {c.aliases.length ? msg.shell.whatsNew.formerly(c.aliases) : ''}
                  </li>
                ))}
              </ul>
            </div>
          ))}
        </div>
      </Modal>
      <AboutDialog open={dialog === 'about'} onClose={close} />
    </>
  )
}

function AboutDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const boot = useBootstrapInfo(open)
  return (
    <Modal open={open} title={msg.shell.about.title} onClose={onClose} width={440}>
      <DescriptionList
        columns={1}
        items={[
          {
            label: msg.shell.about.version,
            value: <span className="font-mono text-code">{orEmpty(boot.data?.version)}</span>,
          },
          { label: msg.shell.about.buildTime, value: <Time value={boot.data?.buildTime} /> },
        ]}
      />
    </Modal>
  )
}
