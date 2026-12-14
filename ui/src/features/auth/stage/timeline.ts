// 登录页动画的时间线（DESIGN.md 7.9、D31），单位秒。只有纯函数，scene.ts 按它摆每一帧，测试直接测它。
// 三幕：搭建基础服务 → 构建汉得产品 → 服务用户；讲完进入空闲，产品轮流亮起。

/** 三幕各自开始的时间。 */
export const ACTS = [0.3, 4.4, 8.2] as const;
/** 讲完的时间：之后是空闲（产品轮流亮起、数据持续流动）。 */
export const STORY_END = 11.4;
/** 空闲时每个产品亮多久。 */
export const SPOT_PERIOD = 3.2;

/** 基础服务逐个搭起来：开始时间和时长。顺序与 scene.ts 的 INFRA 一致。 */
export const INFRA_START = [0.9, 1.5, 2.1, 2.7, 3.3] as const;
export const INFRA_BUILD = 0.75;
/** 走线：从各个基础服务连到中心。 */
export const TRACE_START = 3.6;
export const TRACE_DUR = 0.8;

/** 第二幕：中心光柱、产品层、H-ZERO、其余产品依次就位。 */
export const BEAM_START = 4.4;
export const LAYER_START = 4.7;
export const CORE_PRODUCT_START = 5.1;
export const RING_START = 5.9;
export const RING_STEP = 0.16;
export const PRODUCT_RISE = 0.7;

/** 第三幕：用户出现、连线、数据开始流动。 */
export const USERS_START = 8.3;
export const USER_STEP = 0.12;
export const FLOW_START = 9.0;
export const FLOW_DUR = 1.2;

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

/** 环上第 i 个产品开始升起的时间（不含 H-ZERO）。 */
export const ringStart = (i: number): number => RING_START + i * RING_STEP;
