// 消息目录（DESIGN.md 9.6）。本次只提供简体中文；组件里不写中文字面量，一律从这里取。
// 各分组的文案放在 zh-CN/ 下按分组分文件，在这里汇总。
import { common } from "./zh-CN/common";
import { shell } from "./zh-CN/shell";
import { showcase } from "./zh-CN/showcase";
import { status } from "./zh-CN/status";

export const msg = {
  common,
  status,
  shell,
  showcase,
};

export type Messages = typeof msg;
