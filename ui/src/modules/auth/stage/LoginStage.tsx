// 登录页左边的动画。窄屏不画；系统要求减少动效或浏览器在省流量时只放一张静帧。
import { useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { Pause, Play, RotateCcw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { text as T } from './text'
import { attachPlayer, type Status } from './playback'
import { createScene } from './scene'
import { DURATION, STILL } from './timeline'
import s from './stage.module.css'

const WIDE = '(min-width: 64em)'
const REDUCE = '(prefers-reduced-motion: reduce)'
const network = () =>
  (navigator as Navigator & { connection?: EventTarget & { saveData?: boolean } }).connection

function mode() {
  if (!window.matchMedia?.(WIDE).matches) return 'narrow'
  return window.matchMedia(REDUCE).matches || network()?.saveData ? 'still' : 'motion'
}
function subscribe(change: () => void) {
  const rules = [window.matchMedia?.(WIDE), window.matchMedia?.(REDUCE), network()]
  for (const rule of rules) rule?.addEventListener?.('change', change)
  return () => {
    for (const rule of rules) rule?.removeEventListener?.('change', change)
  }
}

export function LoginStage() {
  const policy = useSyncExternalStore(subscribe, mode)
  if (policy === 'narrow') return null
  return (
    <aside aria-label={T.label} className={s.stage}>
      {policy === 'still' ? <Still /> : <Player />}
    </aside>
  )
}

/** 静帧：同一个画面停在四幕演完的时刻，不启动逐帧更新。 */
function Still() {
  const host = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!host.current) return
    const scene = createScene({ host: host.current })
    scene.seek(STILL)
    return scene.dispose
  }, [])
  return <div ref={host} className={s.frame} role="img" aria-label={T.overview} />
}

function Player() {
  const host = useRef<HTMLDivElement>(null)
  const bar = useRef<HTMLSpanElement>(null)
  const player = useRef<ReturnType<typeof attachPlayer> | null>(null)
  const [status, setStatus] = useState<Status>('playing')
  useEffect(() => {
    if (!host.current) return
    const instance = attachPlayer(host.current, setStatus, (t) => {
      if (bar.current) bar.current.style.transform = 'scaleX(' + t / DURATION + ')'
    })
    player.current = instance
    return () => {
      instance.dispose()
      player.current = null
    }
  }, [])

  const playing = status === 'playing',
    ended = status === 'ended'
  const Icon = playing ? Pause : ended ? RotateCcw : Play
  return (
    <div className={s.player}>
      <span className="sr-only">{T.overview}</span>
      <div ref={host} className={s.frame} aria-hidden />
      <div className={s.controls}>
        <Button
          variant="outline"
          size="sm"
          className="rounded-full"
          onClick={() => player.current?.toggle()}
        >
          <Icon aria-hidden />
          {playing ? T.pause : ended ? T.replay : T.play}
        </Button>
        <div className={s.track} aria-hidden>
          <span ref={bar} />
        </div>
      </div>
    </div>
  )
}
