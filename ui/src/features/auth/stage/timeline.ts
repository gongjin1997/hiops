// 秒。实时、逐帧导出和静帧取景共用同一只时钟。
export const DURATION = 24;
export const STILL = 22.7;
export const CUES = [0, 5.2, 10.4, 13.7, 16.5, 20.8] as const;
export const SUBMIT = 12.2;
export const APPROVE = 15.83;
export const ARRIVE = 20.8;
export const phase = (t: number) => CUES.reduce<number>((n, at) => n + Number(t >= at), -1);
export const clamp = (x: number) => Math.min(1, Math.max(0, x));
export const progress = (t: number, a: number, b: number) => clamp((t - a) / (b - a));
export const mix = (a: number, b: number, f: number) => a + (b - a) * f;
export function ease(t: number, start: number, end: number) {
  const u = progress(t, start, end);
  return u * u * (3 - 2 * u);
}
export const press = (t: number, at: number) => ease(t, at - 0.42, at) - ease(t, at + 0.13, at + 0.52);
export const queuePosition = (t: number) => ease(t, 17.8, 18.22) + ease(t, 18.58, 19) + ease(t, 19.34, 19.84);
export function journey(t: number) {
  return {
    built: ease(t, 3.2, 4.8),
    dock: ease(t, 5.2, 7.26),
    lock: ease(t, 7.22, 7.85),
    boot: ease(t, 7.86, 9.32),
    office: ease(t, 10.03, 11.18),
    submitted: t >= SUBMIT,
    approved: t >= APPROVE,
    queued: t >= 17.45 && t < 19.84,
    delivered: t >= ARRIVE,
  };
}
