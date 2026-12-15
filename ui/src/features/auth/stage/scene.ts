import {
  DirectionalLight,
  HemisphereLight,
  Mesh,
  MeshBasicMaterial,
  OrthographicCamera,
  PlaneGeometry,
  Scene,
  WebGLRenderer,
} from "three";
import { buildLab } from "./infra";
import { createKit, group, surface, V } from "./kit";
import { platform } from "./platform";
import { business } from "./sites";
import { backdrop, brandAsset, headings } from "./screens";
import { DURATION, ease, phase } from "./timeline";

export const ASPECT = 1080 / 960;
interface Options {
  canvas: HTMLCanvasElement;
  context: WebGL2RenderingContext;
  fail: (seconds: number) => void;
  stop: (ended: boolean) => void;
  progress?: (seconds: number) => void;
}
export type LoginScene = {
  seek: (time: number) => void;
  play: () => void;
  pause: () => void;
  dispose: () => void;
  time: () => number;
};

export async function createLoginScene({ canvas, context, fail, stop, progress }: Options): Promise<LoginScene> {
  // 使用与离线出帧一致的站内字体。字体失败时沿用系统字体，不影响认证。
  const [brand] = await Promise.all([
    brandAsset(),
    document.fonts.load('700 40px "Noto Sans SC"').catch(() => {}),
    document.fonts.load("600 40px Inter").catch(() => {}),
  ]);
  if (context.isContextLost()) throw new Error("WebGL context lost");
  const k = createKit();
  const renderer = new WebGLRenderer({ canvas, context, antialias: true, alpha: false });
  try {
    const scene = new Scene();
    const cam = new OrthographicCamera(-1, 1, 1, -1, 0.1, 90);
    const stage = group(scene);
    scene.background = k.texture(backdrop());
    const key = new DirectionalLight(0xfff3de, 2.04);
    key.position.set(-5, 9, 5);
    const rim = new DirectionalLight(0xc5e8ff, 1.44);
    rim.position.set(2, 5, -7);
    scene.add(key, rim, new HemisphereLight(0xe9f8ff, 0xffd4bd, 1.61));
    platform(k, stage);
    const lab = buildLab(k, stage, brand);
    const trip = business(k, stage);
    const g = surface(1080, 210);
    const map = k.texture(g);
    const heading = new Mesh(
      k.own(new PlaneGeometry(1, 1)),
      k.own(
        new MeshBasicMaterial({
          map,
          transparent: true,
          depthTest: false,
          depthWrite: false,
        }),
      ),
    );
    heading.renderOrder = 100;
    scene.add(cam);
    cam.add(heading);
    let act = -1,
      frame = 0,
      time = 0,
      last = 0,
      slow = 0;
    let playing = false,
      disposed = false,
      low = false;
    function draw(t: number) {
      const deployment = ease(t, 4.6, 7.59) - ease(t, 9.22, 10.986);
      const employee = ease(t, 10.13, 11.96) - ease(t, 12.69, 14.12);
      const review = ease(t, 12.79, 14.52) - ease(t, 16.11, 17.49);
      const queue = ease(t, 16.438, 17.991) - ease(t, 19.4, 20.98);
      const finish = ease(t, 19.32, 21.61);
      const width = 14.951 - 2.723 * deployment - 4.827 * (employee + review) - 2.376 * queue - 1.058 * finish;
      const h = width / ASPECT;
      const az =
        0.295 - 0.481 * ease(t, 0, 5.8) + 0.204 * ease(t, 5.8, 10.54) - 0.25 * employee + 0.255 * review - 0.16 * finish;
      const up = 0.407 - 0.105 * deployment - 0.132 * (employee + review) - 0.084 * queue - 0.145 * finish;
      const pt = V(
        -2.37 * employee + 2.37 * review - 0.114 * finish,
        2.25 + 0.299 * deployment + 0.851 * (employee + review) + 0.567 * queue + 0.26 * finish,
        -0.35 * deployment + 0.38 * queue,
      );
      cam.position.copy(pt).addScaledVector(V(Math.sin(az) * Math.cos(up), Math.sin(up), Math.cos(az) * Math.cos(up)), 27);
      cam.lookAt(pt);
      cam.left = -width / 2;
      cam.right = width / 2;
      cam.top = 0.586 * h;
      cam.bottom = -0.414 * h;
      cam.updateProjectionMatrix();
      heading.position.set(0, cam.top - (h * 105) / 960, -1);
      heading.scale.set(width, (h * 210) / 960, 1);
      const next = phase(t);
      if (act !== next) {
        act = next;
        headings(g, act);
        map.needsUpdate = true;
      }
      lab(t);
      trip(t);
      renderer.render(scene, cam);
      progress?.(t);
    }
    const resize = () => {
      const w = Math.round(Math.min(low ? 624 : 1440, (canvas.clientWidth || 960) * Math.min(1.8, devicePixelRatio)));
      renderer.setSize(w, Math.round(w / ASPECT), false);
      draw(time);
    };
    const pause = () => {
      playing = false;
      cancelAnimationFrame(frame);
    };
    const tick = (now: number) => {
      if (!playing || disposed) return;
      frame = requestAnimationFrame(tick);
      if (last && now - last < 1000 / 30 - 1) return;
      const dt = last ? now - last : 0;
      last = now;
      time = Math.min(DURATION, time + Math.min(dt, 133) / 1000);
      try {
        draw(time);
        slow = dt > 70 ? slow + 1 : 0;
        if (time >= DURATION) {
          pause();
          stop(true);
        } else if (slow >= 18) {
          slow = 0;
          if (low) {
            pause();
            stop(false);
          } else {
            low = true;
            resize();
          }
        }
      } catch {
        pause();
        fail(time);
      }
    };
    const play = () => {
      if (playing || disposed) return;
      if (time >= DURATION) time = 0;
      playing = true;
      last = slow = 0;
      frame = requestAnimationFrame(tick);
    };
    const observer = new ResizeObserver(() => {
      if (!disposed)
        try {
          resize();
        } catch {
          pause();
          fail(time);
        }
    });
    resize();
    observer.observe(canvas);
    return {
      pause,
      play,
      time: () => time,
      seek(t: number) {
        pause();
        time = Math.max(0, Math.min(t, DURATION));
        draw(time);
      },
      dispose() {
        if (disposed) return;
        disposed = true;
        pause();
        observer.disconnect();
        k.dispose();
        renderer.dispose();
      },
    };
  } catch (error) {
    k.dispose();
    renderer.dispose();
    throw error;
  }
}
