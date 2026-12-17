// docs/design/页面设计.md 7.9、D31。只跟随显示偏好与会话检查，不订阅认证步骤或表单内容。
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Button } from "antd";
import { Pause, Play, RotateCcw } from "lucide-react";
import { msg } from "@/i18n";
import { attachPlayer, type Status } from "./media/playback";
import poster from "./media/trip.webp?url";
import { DURATION } from "./timeline";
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

export function StageStatic() {
  return (
    <div className={s.frame}>
      <img src={poster} width={1080} height={960} alt={T.overview} />
    </div>
  );
}

function Player() {
  const host = useRef<HTMLDivElement>(null);
  const bar = useRef<HTMLSpanElement>(null);
  const player = useRef<ReturnType<typeof attachPlayer> | null>(null);
  const [status, setStatus] = useState<Status>("loading");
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

  if (status === "poster") return <StageStatic />;
  const playing = status === "playing",
    ended = status === "ended";
  const Icon = playing ? Pause : ended ? RotateCcw : Play;
  return (
    <div className={s.player}>
      <span className="hi-visually-hidden">{T.overview}</span>
      <div ref={host} className={s.frame} aria-hidden data-loading={status === "loading"} />
      <div className={s.controls} style={{ visibility: status === "loading" ? "hidden" : "visible" }}>
        <Button shape="round" icon={<Icon size={16} aria-hidden />} onClick={() => player.current?.toggle()}>
          {playing ? T.pause : ended ? T.replay : T.play}
        </Button>
        <div className={s.track} aria-hidden>
          <span ref={bar} />
        </div>
      </div>
    </div>
  );
}
