// docs/design/页面设计.md 7.9、D31、D76。只跟随显示偏好与会话检查，不订阅认证步骤或表单内容。
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Button } from "@/kit";
import { Pause, Play, RotateCcw } from "lucide-react";
import { msg } from "@/i18n";
import { attachPlayer, type Status } from "./playback";
import { createScene } from "./scene";
import { DURATION, STILL } from "./timeline";
import s from "./stage.module.css";

const T = msg.auth.stage;
const WIDE = "(min-width: 64em)";
const REDUCE = "(prefers-reduced-motion: reduce)";
const network = () => (navigator as Navigator & { connection?: EventTarget & { saveData?: boolean } }).connection;

function mode() {
  if (!window.matchMedia?.(WIDE).matches) return "narrow";
  return window.matchMedia(REDUCE).matches || network()?.saveData ? "still" : "motion";
}
function subscribe(change: () => void) {
  const rules = [window.matchMedia?.(WIDE), window.matchMedia?.(REDUCE), network()];
  for (const rule of rules) rule?.addEventListener?.("change", change);
  return () => {
    for (const rule of rules) rule?.removeEventListener?.("change", change);
  };
}

export function LoginStage({ active }: { active: boolean }) {
  const policy = useSyncExternalStore(subscribe, mode);
  // 改密成功后登录页会再次检查会话。只用首次检查决定启动时刻，复查时保留原播放器。
  const [started, setStarted] = useState(active);
  if (active && !started) setStarted(true);
  if (policy === "narrow") return null;
  return (
    <aside aria-label={T.label} className={s.stage}>
      {started && (policy === "still" ? <StageStatic /> : <Player />)}
    </aside>
  );
}

/** 静帧：同一个画面停在四幕演完的时刻，不启动逐帧更新。 */
export function StageStatic() {
  const host = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!host.current) return;
    const scene = createScene({ host: host.current });
    scene.seek(STILL);
    return scene.dispose;
  }, []);
  return <div ref={host} className={s.frame} role="img" aria-label={T.overview} />;
}

function Player() {
  const host = useRef<HTMLDivElement>(null);
  const bar = useRef<HTMLSpanElement>(null);
  const player = useRef<ReturnType<typeof attachPlayer> | null>(null);
  const [status, setStatus] = useState<Status>("playing");
  useEffect(() => {
    if (!host.current) return;
    const instance = attachPlayer(host.current, setStatus, (t) => {
      if (bar.current) bar.current.style.transform = "scaleX(" + t / DURATION + ")";
    });
    player.current = instance;
    return () => {
      instance.dispose();
      player.current = null;
    };
  }, []);

  const playing = status === "playing",
    ended = status === "ended";
  const Icon = playing ? Pause : ended ? RotateCcw : Play;
  return (
    <div className={s.player}>
      <span className="sr-only">{T.overview}</span>
      <div ref={host} className={s.frame} aria-hidden />
      <div className="h-12 flex items-center mt-2 mb-0 mx-[5.36%] gap-4">
        <Button variant="outline" className="rounded-full" onClick={() => player.current?.toggle()}><Icon aria-hidden />
          {playing ? T.pause : ended ? T.replay : T.play}
        </Button>
        <div className={s.track} aria-hidden>
          <span ref={bar} />
        </div>
      </div>
    </div>
  );
}
