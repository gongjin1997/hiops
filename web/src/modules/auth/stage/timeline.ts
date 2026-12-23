// 登录舞台的分镜，单位秒：沟通资源、搭建底层环境、部署汉得产品、服务用户（docs/design/页面设计.md 7.9）。
export const DURATION = 28;
/** 静帧取景：四幕都演完，用户收到了结果。 */
export const STILL = 27;
/** 四幕各自的开头。 */
export const CUES = [0, 6.2, 14, 20.8] as const;
/** 四项资源逐项勾上；客户按下确认；工程师先后按下搭建和部署。 */
export const CHECKS = [1.5, 2.2, 2.9, 3.6] as const;
export const CONFIRM = 4.7;
export const BUILD = 7;
export const DEPLOY = 14.7;
/** 底层环境从下往上：基础资源、容器平台，再依次放上五个组件，最后盖上部署层。 */
export const BASE = 7.2;
export const CLUSTER = 8.3;
export const SERVICES = [9.4, 9.95, 10.5, 11.05, 11.6] as const;
export const READY = 13.2;
/** 产品一个接一个落位，落定要 LAND 秒。 */
export const LAND = 0.7;
export const PRODUCTS = Array.from({ length: 11 }, (_, i) => 15.1 + i * 0.4);
export const LIVE = PRODUCTS[10] + LAND;
/** 两位用户先后发起请求、收到结果。 */
export const REQUESTS = [22.9, 23.7] as const;
export const ANSWER = 1.3;

const clamp = (x: number) => Math.min(1, Math.max(0, x));
export const progress = (t: number, a: number, b: number) => clamp((t - a) / (b - a));
export const mix = (a: number, b: number, f: number) => a + (b - a) * f;
export function ease(t: number, start: number, end: number) {
  const u = progress(t, start, end);
  return u * u * (3 - 2 * u);
}
export const press = (t: number, at: number) => ease(t, at - 0.42, at) - ease(t, at + 0.13, at + 0.52);
/** 落下：离落点的高度从 1 加速到 0，着地后轻弹一下。 */
export function fall(t: number, at: number) {
  const u = progress(t, at, at + LAND * 0.7);
  return u < 1 ? 1 - u * u : 0.035 * Math.sin(Math.PI * progress(t, at + LAND * 0.7, at + LAND));
}
