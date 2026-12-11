// 消息目录（DESIGN.md 9.6）。本次只提供简体中文；组件里不写中文字面量，一律从这里取。
// 各分组的文案放在 zh-CN/ 下按分组分文件，在这里汇总。
import { common } from "./zh-CN/common";
import { shell } from "./zh-CN/shell";
import { showcase } from "./zh-CN/showcase";
import { status } from "./zh-CN/status";
import { home } from "./zh-CN/home";
import { approvals } from "./zh-CN/approvals";
import { delivery } from "./zh-CN/delivery";
import { release } from "./zh-CN/release";
import { apps } from "./zh-CN/apps";
import { assets } from "./zh-CN/assets";
import { config } from "./zh-CN/config";
import { ops } from "./zh-CN/ops";
import { apiMsg } from "./zh-CN/api";
import { monitor } from "./zh-CN/monitor";
import { audit } from "./zh-CN/audit";
import { admin } from "./zh-CN/admin";
import { account } from "./zh-CN/account";
import { auth } from "./zh-CN/auth";

export const msg = {
  common,
  status,
  shell,
  showcase,
  home: home,
  approvals: approvals,
  delivery: delivery,
  release: release,
  apps: apps,
  assets: assets,
  config: config,
  ops: ops,
  api: apiMsg,
  monitor: monitor,
  audit: audit,
  admin: admin,
  account: account,
  auth: auth,
};

export type Messages = typeof msg;
