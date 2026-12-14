// 登录页动画的时间线（DESIGN.md 7.9、D31），单位秒。只有纯函数，scene.ts 按它摆每一帧，测试直接测它。
// 三幕：Hand Infra 搭建基础服务 → 构建汉得产品 → 服务用户；讲完进入空闲，产品轮流亮起并讲它的寓意。

/** 三幕各自开始的时间。 */
export const ACTS = [0.3, 5.0, 9.0] as const;
/** 讲完的时间：之后是空闲（产品轮流亮起、数据持续流动）。 */
export const STORY_END = 12.4;
/** 空闲时每个产品亮多久（够读完一句寓意）。 */
export const SPOT_PERIOD = 4.0;

/** 第一幕：平台升起，侧面的 HAND INFRA 点阵逐列点亮，八种基础服务一格格搭起来，中心枢纽，走线。 */
export const PLATFORM_RISE = 0.5;
export const SIGN_START = 0.5;
export const SIGN_DUR = 1.2;
export const INFRA_START = [1.0, 1.42, 1.84, 2.26, 2.68, 3.1, 3.52, 3.94] as const;
export const INFRA_BUILD = 0.9;
export const CORE_START = 4.1;
export const CORE_BUILD = 0.6;
export const TRACE_START = 4.3;
export const TRACE_DUR = 0.6;

/** 第二幕：光柱、产品层、H-ZERO、其余产品依次升起（环上按顺序）。 */
export const BEAM_START = 5.0;
export const LAYER_START = 5.3;
export const CORE_PRODUCT_START = 5.8;
export const RING_START = 6.4;
export const RING_STEP = 0.2;
export const PRODUCT_RISE = 0.7;

/** 第三幕：四种用户场景搭起来，产品层连线过去，数据开始流动。 */
export const SITES_START = 9.1;
export const SITE_STEP = 0.3;
export const SITE_BUILD = 0.8;
export const FLOW_START = 10.2;
export const FLOW_DUR = 1.0;

export const clamp01 = (x: number): number => Math.min(1, Math.max(0, x));

/** start 之后 dur 秒内从 0 走到 1。 */
export const progress = (t: number, start: number, dur: number): number => (dur <= 0 ? (t >= start ? 1 : 0) : clamp01((t - start) / dur));

export const easeOutCubic = (x: number): number => 1 - (1 - x) ** 3;
export const easeInOutCubic = (x: number): number => (x < 0.5 ? 4 * x ** 3 : 1 - (-2 * x + 2) ** 3 / 2);
/** 落地时略微冲过头再回来。 */
export const easeOutBack = (x: number): number => {
  const c1 = 1.4;
  const c3 = c1 + 1;
  return 1 + c3 * (x - 1) ** 3 + c1 * (x - 1) ** 2;
};

/** 当前是第几幕（0、1、2）；讲完后返回 3。 */
export function actAt(t: number): number {
  if (t >= STORY_END) return 3;
  if (t >= ACTS[2]) return 2;
  if (t >= ACTS[1]) return 1;
  return 0;
}

/** 空闲时亮起的产品序号；讲完之前返回 -1。第一个亮的是 H-ZERO（序号 0）。 */
export function spotlightAt(t: number, count: number): number {
  if (t < STORY_END || count <= 0) return -1;
  return Math.floor((t - STORY_END) / SPOT_PERIOD) % count;
}

/** 亮起的强度：进入时 0.4 秒升到 1，离开前 0.4 秒降到 0，中间保持 1。 */
export function spotlightLevel(t: number): number {
  if (t < STORY_END) return 0;
  const local = (t - STORY_END) % SPOT_PERIOD;
  return Math.min(clamp01(local / 0.4), clamp01((SPOT_PERIOD - local) / 0.4));
}

/** 这一轮亮起已经过了几秒（0 到 SPOT_PERIOD）。 */
export const spotlightLocal = (t: number): number => (t < STORY_END ? 0 : (t - STORY_END) % SPOT_PERIOD);

/** 环上第 slot 个位置的产品开始升起的时间（不含 H-ZERO）。 */
export const ringStart = (slot: number): number => RING_START + slot * RING_STEP;
