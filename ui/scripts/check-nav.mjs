// 构建时导航清单校验（DESIGN.md 2.10：12 个一级 + 42 个四字二级菜单，路由段唯一，别名不重复）。
import assert from "node:assert/strict";
import { NAV_GROUPS, ALL_NAV_LEAVES } from "../src/lib/nav-manifest.js";

assert.equal(NAV_GROUPS.length, 12, `一级菜单必须为 12 个，当前 ${NAV_GROUPS.length}`);

let subCount = 0;
const seenKeys = new Set();
const seenSegments = new Set();
const seenAliases = new Map();

for (const g of NAV_GROUPS) {
  assert.ok(g.key && g.name, `一级菜单缺少 key 或 name`);
  assert.equal([...g.name].length, 4, `一级菜单「${g.name}」必须为四个字`);
  assert.ok(!seenKeys.has(g.key), `重复菜单 key: ${g.key}`);
  seenKeys.add(g.key);

  for (const ch of g.children || []) {
    subCount += 1;
    assert.ok(ch.key && ch.name && ch.segment, `二级菜单缺少必填字段: ${JSON.stringify(ch)}`);
    assert.equal([...ch.name].length, 4, `二级菜单「${ch.name}」必须为四个字`);
    assert.ok(!seenKeys.has(ch.key), `重复菜单 key: ${ch.key}`);
    seenKeys.add(ch.key);
  }
}

assert.equal(subCount, 42, `二级菜单必须为 42 个，当前 ${subCount}`);

for (const leaf of ALL_NAV_LEAVES) {
  for (const seg of [leaf.segment, ...(leaf.altSegments || [])]) {
    assert.ok(!seenSegments.has(seg), `重复路由路径段: ${seg}`);
    seenSegments.add(seg);
  }
  for (const alias of leaf.aliases || []) {
    assert.ok(!seenAliases.has(alias), `重复旧菜单别名「${alias}」（${seenAliases.get(alias)} 与 ${leaf.key}）`);
    seenAliases.set(alias, leaf.key);
  }
}

console.log(`PASS nav-manifest check: ${NAV_GROUPS.length} top menus, ${subCount} 4-char submenus, ${seenAliases.size} unique aliases`);
