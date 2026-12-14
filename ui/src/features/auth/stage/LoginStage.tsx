// 登录页左侧（DESIGN.md 7.9、D31）：三幕说明 + three.js 动画（Hand Infra 团队搭建基础服务 → 汉得产品 → 服务用户）。
// - 宽度不到 1024 时整块不渲染，登录页与原来一样只有表单；
// - 动画分块在会话检查结束、表单可用之后才加载，不拖慢登录；
// - 不支持 WebGL、加载失败或浏览器开了省流量时，显示静态的分层图；系统要求减少动态效果时只画讲完后的一帧。
import { useEffect, useRef, useState } from "react";
import { msg } from "@/i18n";
import { INFRA, PRODUCTS, svgDataUrl } from "./products";
import type { Insets, LoginScene } from "./scene";
import s from "./stage.module.css";

const T = msg.auth.stage;
const WIDE = "(min-width: 64em)";
const REDUCE = "(prefers-reduced-motion: reduce)";
/** 画面四周给场景留的边（CSS 像素）；顶部另外让出三幕说明的高度。 */
const EDGE = 40;

type Mode = "loading" | "live" | "static";

const matches = (query: string): boolean => typeof window.matchMedia === "function" && window.matchMedia(query).matches;
const saveData = (): boolean => Boolean((navigator as Navigator & { connection?: { saveData?: boolean } }).connection?.saveData);
/** 先试一下能否创建 WebGL 上下文：不能就直接用静态图，不下载动画分块。 */
const canWebGL = (): boolean => {
  try {
    const probe = document.createElement("canvas");
    const gl = probe.getContext("webgl2") ?? probe.getContext("webgl");
    gl?.getExtension("WEBGL_lose_context")?.loseContext();
    return gl !== null;
  } catch {
    return false;
  }
};

export function LoginStage({ active }: { active: boolean }) {
  const [wide, setWide] = useState(() => matches(WIDE));
  useEffect(() => {
    if (typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia(WIDE);
    const onChange = () => setWide(mq.matches);
    mq.addEventListener?.("change", onChange);
    return () => mq.removeEventListener?.("change", onChange);
  }, []);
  return wide ? <Stage active={active} /> : null;
}

function Stage({ active }: { active: boolean }) {
  const host = useRef<HTMLElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const story = useRef<HTMLDivElement>(null);
  const labels = useRef(new Map<string, HTMLElement>());
  const [mode, setMode] = useState<Mode>("loading");
  const [act, setAct] = useState(0);

  useEffect(() => {
    if (!active) return;
    if (saveData() || !canWebGL()) {
      setMode("static");
      return;
    }
    let gone = false;
    let scene: LoginScene | null = null;
    import("./scene")
      .then(({ createLoginScene }) => {
        if (gone || !canvas.current || !host.current) return;
        scene = createLoginScene({
          canvas: canvas.current,
          host: host.current,
          products: PRODUCTS,
          labels: labels.current,
          insets: () => insetsOf(host.current, story.current),
          reducedMotion: matches(REDUCE),
          onAct: (a) => !gone && setAct(a),
          onReady: () => !gone && setMode("live"),
          onFail: () => !gone && setMode("static"),
        });
        // 开发时可以在控制台跳到某一时刻：document.querySelector("canvas").hiopsStage.seek(6)
        if (import.meta.env.DEV) Object.assign(canvas.current, { hiopsStage: scene });
      })
      .catch(() => {
        if (!gone) setMode("static");
      });
    return () => {
      gone = true;
      scene?.dispose();
    };
  }, [active]);

  const current = mode === "static" ? 3 : act;
  const told = Math.min(current, T.steps.length - 1);
  const keep = (id: string) => (el: HTMLElement | null) => {
    if (el) labels.current.set(id, el);
    else labels.current.delete(id);
  };

  return (
    <aside ref={host} className={mode === "live" ? `${s.stage} ${s.live}` : s.stage} aria-label={T.label}>
      {mode === "static" ? <StageStatic /> : <canvas ref={canvas} className={s.canvas} aria-hidden />}
      <div ref={story} className={s.story}>
        <ol className={s.steps}>
          {T.steps.map((step, i) => (
            <li key={step.title} className={i === current ? `${s.step} ${s.current}` : i < current ? `${s.step} ${s.done}` : s.step}>
              <span className={s.num} aria-hidden>{`0${i + 1}`}</span>
              <span className={s.stepTitle}>{step.title}</span>
            </li>
          ))}
        </ol>
        <p key={told} className={s.stepDesc}>{T.steps[told].desc}</p>
      </div>
      {mode !== "static" && (
        <div className={s.labels} aria-hidden>
          {INFRA.map((id) => (
            <div key={id} ref={keep(id)} className={s.infraLabel}>
              <span>{T.infra[id]}</span>
            </div>
          ))}
          {PRODUCTS.map((p) => (
            <div key={p.id} ref={keep(p.id)} className={s.productLabel}>
              <span className={s.productCard}>
                <span className={s.productName}>{T.products[p.id].name}</span>
                <span className={s.productDesc}>{T.products[p.id].desc}</span>
              </span>
            </div>
          ))}
        </div>
      )}
    </aside>
  );
}

function insetsOf(host: HTMLElement | null, story: HTMLElement | null): Insets {
  if (!host || !story) return { top: EDGE, right: EDGE, bottom: EDGE, left: EDGE };
  const top = story.getBoundingClientRect().bottom - host.getBoundingClientRect().top;
  return { top: top + EDGE / 2, right: EDGE, bottom: EDGE, left: EDGE };
}

/** 没有动画时的静态分层图：用户 / 汉得产品 / 基础服务。 */
export function StageStatic() {
  return (
    <div className={s.static}>
      <div className={s.layer}>
        <span className={s.layerName}>{T.layers.users}</span>
        <span className={s.people} aria-hidden>
          {[1, 2, 3, 4, 5, 6].map((i) => (
            <span key={i} className={s.person} data-tone={i} />
          ))}
        </span>
      </div>
      <div className={s.layer}>
        <span className={s.layerName}>{T.layers.products}</span>
        <ul className={s.icons}>
          {PRODUCTS.map((p) => (
            <li key={p.id} className={s.icon}>
              <img src={svgDataUrl(p.svg)} alt="" />
              <span>{T.products[p.id].name}</span>
            </li>
          ))}
        </ul>
      </div>
      <div className={s.layer}>
        <span className={s.layerName}>{T.layers.infra}</span>
        <ul className={s.chips}>
          {INFRA.map((id) => (
            <li key={id} className={s.chip}>{T.infra[id]}</li>
          ))}
        </ul>
      </div>
    </div>
  );
}
