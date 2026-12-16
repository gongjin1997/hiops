import { afterEach, expect, it } from "vitest";
import type { NavNode } from "@/lib/auth";
import { allPages, type NavPage } from "../nav";
import { recentPages, recordVisit } from "../shell/SearchPalette";
import { visibleNav } from "../shell/Sidebar";

const node = (key: string, children?: NavNode[], scope: NavNode["scope"] = "environment"): NavNode =>
  ({ key, name: key, defaultName: key, showOrder: 10, path: "", scope, children });
const root = node("ops", [node("ops.scripts"), node("ops.command")]);
const read = new Set(["ops.record:read"]);
const operator = new Set([...read, "ops.command:execute"]);
const page = (key: string): NavPage => allPages().find(p => p.key === key)!;

afterEach(() => localStorage.clear());

it("导航和当前权限同时匹配才列入口，不补回停用菜单", () => {
  expect(visibleNav(undefined, operator)).toEqual([]);
  expect(visibleNav([], operator)).toEqual([]);
  expect(visibleNav([root], new Set())).toEqual([]);
  expect(visibleNav([node("other", [node("ops.scripts")])], read)).toEqual([]);
  expect(visibleNav([node("ops", root.children, "platform")], read)).toEqual([]);
  expect(visibleNav([root], read)[0].children.map(c => c.item.key)).toEqual(["ops.scripts"]);
  expect(visibleNav([node("ops", [node("ops.scripts")])], operator)[0].children).toHaveLength(1);
});

it("沿实际菜单顺序、改名和平台分区，未取得环境权限不显示总览", () => {
  const cmd = { ...node("ops.command"), name: "命令作业", showOrder: 2 };
  const groups = visibleNav([node("ops", [node("ops.scripts"), cmd])], operator);
  expect(groups[0].children.map(c => c.label)).toEqual(["命令作业", "ops.scripts"]);
  const platform = node("system", [node("system.environments", [], "platform")], "platform");
  const visible = visibleNav([node("overview"), platform], new Set(["system.environment:read"]));
  expect(visible.map(g => g.group.key)).toEqual(["admin"]);
});

it("最近访问按身份、环境和可见入口筛选后再取五条，丢弃旧格式", () => {
  localStorage.setItem("hiops.pref.recentVisits", JSON.stringify([{ path: "/console/env/a/ops/scripts", label: "旧记录", at: 1 }]));
  const allowed = [page("ops.scripts"), page("admin.environments")];
  expect(recentPages("me", "a", allowed)).toEqual([]);
  const put = (path: string, env = "a") => recordVisit({ owner: "me", env, path, label: path });
  for (let i = 0; i < 6; i++) put("/console/env/a/ops/scripts?p=" + i);
  put("/console/admin/environments");
  put("/console/env/b/ops/scripts", "b");
  put("/console/env/b/ops/scripts?wrong");
  for (let i = 0; i < 6; i++) put("/console/env/a/ops/commands?p=" + i);
  const actual = recentPages("me", "a", allowed);
  expect(actual).toHaveLength(5);
  expect(actual[0].path).toBe("/console/admin/environments");
  expect(actual[4].path).toBe("/console/env/a/ops/scripts?p=2");
  expect(recentPages("other", "a", allowed)).toEqual([]);
  expect(recentPages("me", "b", allowed).map(r => r.path)).toEqual(["/console/env/b/ops/scripts"]);
  expect(recentPages("me", "a", [])).toEqual([]);
});
