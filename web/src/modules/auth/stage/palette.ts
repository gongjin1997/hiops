// 登录舞台的配色。
export const colors = {
  ivory: 0xfff9ef,
  white: 0xffffff,
  paper: 0xf3f0e8,
  silver: 0xb5c8c9,
  teal: 0x146570,
  dark: 0x193747,
  night: 0x102836,
  ink: 0x183240,
  coral: 0xe66540,
  rust: 0xb94327,
  peach: 0xffb486,
  gold: 0xffb54e,
  mint: 0x49e3af,
  green: 0x06836e,
  aqua: 0x68d5e0,
  blue: 0x2578cd,
  hair: 0x302736,
  skin: 0xf4af83,
  blush: 0xeb8769,
  sole: 0x4b494a,
};

export function css(c: number) {
  return "#" + c.toString(16).padStart(6, "0");
}
