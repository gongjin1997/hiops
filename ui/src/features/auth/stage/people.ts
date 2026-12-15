// 桌面模型。三个角色共用骨架，手指接触台面时由肩、肘和腕共同定位。
import { type Group } from "three";
import { align, colors as C, group, type Kit, V } from "./kit";
import { ease, press } from "./timeline";

type Role = "engineer" | "staff" | "manager";

export function character(k: Kit, stage: Group, role: Role, x: number, z: number, at: number) {
  const left = x < 0;
  const sign = left ? 1 : -1;
  const engineer = role === "engineer",
    staff = role === "staff";
  const root = group(stage, x, 0, z);
  const coat = engineer ? C.teal : staff ? C.coral : 0x365891;
  const skin = engineer ? 0xde9465 : staff ? 0xffbd92 : 0xe9a176;
  const hair = engineer ? 0x262535 : staff ? 0x452932 : 0x303346;
  const body = group(root);
  body.rotation.y = sign * 0.36;
  k.shadow(root, 0, 0.018, 0, 2.6, 1.8);
  k.shadow(root, 0.3, 0.017, -0.22, 3.7, 2.25, 0.5);
  for (const side of [-1, 1]) {
    const hip = group(body, side * 0.325, 0, side * 0.085);
    hip.rotation.y = side * 0.1;
    k.box(hip, C.sole, 0, 0.108, 0.13, 0.57, 0.16, 0.95, 0.077);
    k.box(hip, staff ? C.ivory : C.dark, 0, 0.247, 0.13, 0.58, 0.32, 0.92, 0.15);
    k.box(hip, C.paper, 0, 0.37, 0.26, 0.36, 0.048, 0.1);
    k.drum(hip, engineer ? C.night : 0x314358, 0, 0.907, 0, 0.24, 1.14, 0.297);
    k.drum(hip, 0x435766, 0, 0.49, 0, 0.252, 0.11);
    k.fuse(hip);
  }
  k.box(body, C.dark, 0, 1.48, 0, 1.24, 0.54, 0.77, 0.22);
  k.box(body, coat, 0, 2.05, 0, 1.44, 1.48, 0.94, 0.32);
  k.drum(body, skin, 0, 2.89, 0, 0.345, 0.49);
  k.drum(body, C.ivory, 0, 2.79, 0, 0.51, 0.16, 0.41).scale.z = 0.81;
  k.box(body, C.ivory, 0, 2.21, 0.465, 0.045, 1.04, 0.035, 0.01);
  for (const s of [-1, 1]) {
    k.box(body, C.ivory, s * 0.2, 2.57, 0.446, 0.232, 0.371, 0.094).rotation.z = -s * 0.64;
    if (engineer) k.box(body, 0x58a49d, s * 0.5, 2.09, 0.445, 0.077, 1.04, 0.06);
  }
  // 工牌与工装
  k.box(body, C.night, -0.315, 2.17, 0.488, 0.35, 0.37, 0.055);
  k.box(body, C.ivory, -0.315, 2.14, 0.525, 0.3, 0.265, 0.033, 0.01);
  k.box(body, C.gold, -0.315, 2.355, 0.535, 0.12, 0.086, 0.054, 0.01);
  k.ball(body, coat, -0.368, 2.15, 0.55, 0.06, 0.06, 0.016);
  k.box(body, C.silver, -0.24, 2.15, 0.55, 0.093, 0.035, 0.024, 0);
  if (!staff && !engineer) k.box(body, C.coral, 0, 2.27, 0.52, 0.135, 0.61, 0.075);
  k.fuse(body);

  const head = group(body, 0, 3.68, 0.04);
  k.ball(head, skin, 0, 0.02, 0, 0.91, 1.003, 0.85);
  k.ball(head, skin, 0, -0.24, 0.095, 0.838, 0.72, 0.77);
  k.ball(head, hair, 0, 0.356, -0.135, 0.982, 0.897, 0.962);
  k.ball(head, hair, 0, 0.14, -0.45, 0.98, 0.91, 0.635);
  k.ball(head, hair, -0.325, 0.728, 0.535, 0.715, 0.359, 0.421).rotation.z = 0.34;
  k.ball(head, hair, 0.519, 0.632, 0.437, 0.48, 0.33, 0.35).rotation.z = -0.55;
  for (const side of [-1, 1]) {
    k.ball(head, skin, side * 0.84, -0.19, 0, 0.184, 0.214, 0.139);
    k.ball(head, C.blush, side * 0.926, -0.192, 0.089, 0.065, 0.11, 0.05);
    k.ball(head, hair, side * 0.797, 0.24, 0.164, 0.184, 0.45, 0.306).rotation.z = side * 0.17;
    k.ball(head, hair, side * 0.319, 0.179, 0.804, 0.154, 0.04, 0.037).rotation.z = side * 0.07;
    k.ball(head, C.blush, side * 0.512, -0.328, 0.704, 0.135, 0.068, 0.038).rotation.y = side * 0.53;
    if (!staff && !engineer) {
      k.hoop(head, C.night, side * 0.344, -0.101, 0.878, 0.276, 0.031);
      k.rod(head, C.night, V(side * 0.612, -0.105, 0.86), V(side * 0.876, -0.043, 0.085), 0.03);
    }
    if (staff) k.ball(head, C.gold, side * 0.861, -0.406, 0.076, 0.07);
  }
  if (!staff && !engineer) k.rod(head, C.night, V(-0.071, -0.074, 0.902), V(0.071, -0.074, 0.902), 0.029);
  if (staff) {
    k.ball(head, hair, -0.28, 1.163, -0.364, 0.55, 0.515, 0.546);
    k.hoop(head, C.gold, -0.28, 0.941, -0.337, 0.421, 0.058).rotation.x = Math.PI / 2;
    k.ball(head, hair, -0.526, -0.081, -0.64, 0.52, 0.89, 0.53);
  }
  if (engineer) {
    k.hoop(head, C.dark, 0, 0.26, -0.085, 1.035, 0.084).scale.y = 1.045;
    for (const s of [-1, 1]) {
      k.ball(head, C.night, s * 0.969, -0.04, -0.026, 0.213, 0.408, 0.363);
      k.ball(head, C.coral, s * 1.111, -0.04, -0.026, 0.145, 0.308, 0.27);
      k.ball(head, C.ivory, s * 1.24, -0.04, -0.026, 0.034, 0.13, 0.117);
    }
    k.rod(head, C.dark, V(-1.05, -0.202, 0.015), V(-0.59, -0.515, 0.786), 0.041);
    k.ball(head, C.dark, -0.543, -0.505, 0.807, 0.154, 0.088, 0.104);
  }
  k.ball(head, skin, 0, -0.235, 0.851, 0.092, 0.076, 0.075);
  for (const side of [-1, 1]) k.rod(head, hair, V(0, -0.485, 0.82), V(side * 0.138, -0.435, 0.798), 0.021);
  k.fuse(head);
  const eyes = [-1, 1].map((side) => {
    const eye = group(head, side * 0.325, -0.097, 0.817);
    k.ball(eye, C.night, 0, 0, 0, 0.084, 0.13, 0.059);
    k.ball(eye, C.white, 0.021, 0.047, 0.051, 0.022);
    k.fuse(eye);
    return eye;
  });
  const hands = [-1, 1].map((side) => {
    const upper = k.drum(root, coat, 0, 0, 0, 0.209, 1, 0.267);
    const lower = k.drum(root, coat, 0, 0, 0, 0.166, 1, 0.205);
    const elbow = k.ball(root, coat, 0, 0, 0, 0.209);
    const shoulder = k.ball(root, coat, 0, 0, 0, 0.263);
    const wrist = group(root);
    k.ball(wrist, skin, 0, 0, 0, 0.213, 0.184, 0.235);
    k.ball(wrist, skin, -side * 0.134, 0.058, 0.055, 0.119, 0.102, 0.145);
    k.fuse(wrist);
    return (t: number, push: number) => {
      const active = side === sign;
      const reach = active ? ease(t, at - 1.52, at - 0.54) - ease(t, at + 0.57, at + 1.31) : 0;
      const celebrate = staff && !active ? ease(t, 21.14, 21.88) - 0.11 * Math.sin(Math.max(0, t - 21.88) * 6) : 0;
      const a = V(side * 0.659, 2.395, -side * sign * 0.221);
      const b = V(
        side * (0.911 + 0.188 * reach + 0.26 * celebrate),
        1.847 + 0.189 * reach + 0.72 * celebrate,
        0.195 + 0.396 * reach,
      );
      const c = V(
        side * (0.822 + 0.47 * reach + 0.684 * celebrate),
        1.383 + 0.657 * reach - 0.246 * push + 1.82 * celebrate + 0.028 * Math.sin(3 * t) * (1 - reach),
        0.425 + 0.67 * reach,
      );
      shoulder.position.copy(a);
      elbow.position.copy(b);
      wrist.position.copy(c);
      align(upper, a, b);
      align(lower, b, c);
    };
  });
  return (t: number) => {
    const push = press(t, at);
    head.rotation.y = sign * (0.24 + 0.15 * Math.sin(t * 1.67) - 0.17 * push);
    head.rotation.x = 0.077 + 0.107 * Math.sin(t * 1.85) + 0.29 * push + 0.143 * press(t, 21.8);
    head.rotation.z = 0.037 * Math.sin(1.77 * t);
    head.position.y = 3.68 + 0.036 * Math.sin(t * 2.344);
    const blink = Math.max(0.05, 1 - Math.pow(Math.max(0, Math.cos(t * 2.19 + x)), 180));
    eyes.forEach((o) => (o.scale.y = blink));
    hands.forEach((move) => move(t, push));
    return push;
  };
}
