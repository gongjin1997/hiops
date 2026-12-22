// 播放、暂停和重播。用户的播放意图独立于标签页是否可见：隐藏时停下，回来只恢复原本在播的。
import { createScene } from "./scene";

export type Status = "playing" | "paused" | "ended";

export function attachPlayer(host: HTMLElement, notify: (status: Status) => void, progress: (seconds: number) => void) {
  let wanted = true;
  let ended = false;
  const scene = createScene({
    host,
    progress,
    ended() {
      wanted = false;
      ended = true;
      apply();
    },
  });
  function apply() {
    const run = wanted && !document.hidden;
    if (run) scene.play();
    else scene.pause();
    notify(run ? "playing" : ended ? "ended" : "paused");
  }
  // 给截图脚本用（docs/design/mockups/login-shots.cjs）：停在指定的时刻
  if (import.meta.env.DEV)
    Object.assign(host, {
      hiopsStage: {
        seek(t: number) {
          wanted = false;
          scene.seek(t);
          apply();
        },
      },
    });
  document.addEventListener("visibilitychange", apply);
  apply();
  return {
    toggle() {
      if (ended) scene.seek(0);
      ended = false;
      wanted = !wanted;
      apply();
    },
    dispose() {
      document.removeEventListener("visibilitychange", apply);
      scene.dispose();
    },
  };
}
