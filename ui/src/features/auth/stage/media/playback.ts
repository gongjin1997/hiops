// 每次挂载只有一个画面。Three.js 分块、视频和静帧不会并行预取。
import type { LoginScene } from "../scene";
import { DURATION } from "../timeline";
import mp4 from "./trip.mp4?url";
import webm from "./trip.webm?url";

export type Status = "loading" | "playing" | "paused" | "ended" | "poster";

const formats = [
  { type: 'video/mp4; codecs="avc1.4D4028"', url: mp4 },
  { type: 'video/webm; codecs="vp9"', url: webm },
];

export function attachPlayer(host: HTMLElement, notify: (status: Status) => void, progress: (seconds: number) => void) {
  let live: LoginScene | undefined;
  let movie: HTMLVideoElement | undefined;
  let disposed = false;
  let fallback = false;
  let ready = false;
  // 用户的播放意图独立于标签页可见性和解码器状态。
  let wanted = true;
  let ended = false;
  let at = 0,
    attempt = 0,
    index = 0;
  let timer: number | undefined;
  const canvas = document.createElement("canvas");
  let gl: WebGL2RenderingContext | null = null;
  const time = () => live?.time() ?? (movie?.readyState ? movie.currentTime : at);

  function applyIntent() {
    const revision = ++attempt;
    if (disposed || !ready) return;
    if (!wanted || document.hidden) {
      live?.pause();
      movie?.pause();
      notify(ended ? "ended" : "paused");
      return;
    }
    notify("playing");
    if (live) live.play();
    if (movie) {
      const refused = (error: unknown) => {
        if (disposed || attempt !== revision) return;
        if (error instanceof DOMException && error.name === "NotSupportedError") {
          nextFormat();
          return;
        }
        // 浏览器要求用户激活。保留当前媒体，下一次 play 直接在按钮事件中执行。
        wanted = false;
        applyIntent();
      };
      try {
        void movie.play().catch(refused);
      } catch (error) {
        refused(error);
      }
    }
  }

  function stop(finished: boolean) {
    wanted = false;
    ended = finished;
    progress(time());
    applyIntent();
  }

  function clearMovie() {
    clearTimeout(timer);
    ++attempt;
    ready = false;
    if (!movie) return;
    movie.onloadedmetadata = movie.onloadeddata = movie.ontimeupdate = movie.onended = movie.onerror = movie.onpause = null;
    movie.pause();
    movie.removeAttribute("src");
    movie.load();
    movie.remove();
    movie = undefined;
  }

  function nextFormat() {
    if (disposed) return;
    if (movie && movie.currentTime > 0) at = movie.currentTime;
    clearMovie();
    const v = document.createElement("video");
    while (index < formats.length && !v.canPlayType(formats[index].type)) index++;
    if (index >= formats.length) {
      notify("poster");
      return;
    }
    notify("loading");
    movie = v;
    v.defaultMuted = v.muted = v.playsInline = true;
    v.preload = "auto";
    v.onloadedmetadata = () => {
      if (at > 0) v.currentTime = Math.min(at, v.duration);
    };
    v.onloadeddata = () => {
      clearTimeout(timer);
      ready = true;
      progress(v.currentTime);
      applyIntent();
    };
    v.ontimeupdate = () => progress(v.currentTime);
    v.onended = () => stop(true);
    v.onpause = () => {
      if (!document.hidden && !v.ended && wanted && ready && v.paused) stop(false);
    };
    v.onerror = nextFormat;
    timer = window.setTimeout(nextFormat, 15000);
    host.replaceChildren(v);
    v.src = formats[index++].url;
  }

  function releaseScene() {
    clearTimeout(timer);
    canvas.removeEventListener("webglcontextlost", lost);
    live?.dispose();
    live = undefined;
    if (gl && !gl.isContextLost()) gl.getExtension("WEBGL_lose_context")?.loseContext();
    gl = null;
    canvas.remove();
  }
  function switchToVideo(seconds: number) {
    if (disposed || fallback) return;
    fallback = true;
    at = seconds;
    releaseScene();
    nextFormat();
  }
  function lost(e: Event) {
    e.preventDefault();
    switchToVideo(time());
  }
  async function start() {
    try {
      gl = canvas.getContext("webgl2", { antialias: true, alpha: false });
      if (!gl || gl.isContextLost()) {
        switchToVideo(0);
        return;
      }
      canvas.addEventListener("webglcontextlost", lost);
      host.replaceChildren(canvas);
      timer = window.setTimeout(() => switchToVideo(time()), 12000);
      const { createLoginScene } = await import("../scene");
      if (disposed || fallback || !gl) return;
      const scene = await createLoginScene({ canvas, context: gl, fail: switchToVideo, stop, progress });
      if (disposed || fallback) {
        scene.dispose();
        return;
      }
      clearTimeout(timer);
      live = scene;
      if (import.meta.env.DEV)
        Object.assign(canvas, {
          hiopsStage: {
            time: scene.time,
            seek: (t: number) => {
              scene.seek(t);
              stop(t >= DURATION);
            },
          },
        });
      ready = true;
      applyIntent();
    } catch {
      switchToVideo(0);
    }
  }

  // 让表单先绘制。卸载（含开发模式二次挂载）时取消未开始的探测。
  const frame = requestAnimationFrame(() => void start());
  document.addEventListener("visibilitychange", applyIntent);
  return {
    toggle() {
      if (!ready || disposed) return;
      if (ended) {
        if (movie) movie.currentTime = 0;
        if (live) live.seek(0);
        ended = false;
      }
      wanted = !wanted;
      applyIntent();
    },
    dispose() {
      disposed = true;
      cancelAnimationFrame(frame);
      document.removeEventListener("visibilitychange", applyIntent);
      releaseScene();
      clearMovie();
    },
  };
}
