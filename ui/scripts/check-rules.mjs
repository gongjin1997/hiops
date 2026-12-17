// A04 前端代码自动检查（DESIGN.md 8.10 R1/R5/D24、评审文档 A04 第 2 条）：
// 1. R1：业务页面不允许把 <CodeEditor 或 <Input.TextArea 绑定到 JSON/YAML 表单字段（例外清单：脚本、SQL、配置文件/容器清单、kubeconfig、只读 CodeViewer、原始请求体）；
// 2. R5：业务代码不允许直接调用 toLocaleString / toLocaleDateString / toLocaleTimeString / toISOString 来格式化展示时间；
// 3. D24 / deprecated：业务代码不得调用已废弃或下线的审批、激活、自定义角色、用户组、服务账号、收窄策略等接口路径；
// 4. W08：业务代码禁止自建导出状态色板（*Tone / *_TONE），禁止界面字典直接 `[x] ?? x` 透出原始枚举码（请用 <Status> / statusOf / labelOf）。
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../src/features", import.meta.url));
const openapiPath = fileURLToPath(new URL("../../docs/api/openapi.yaml", import.meta.url));

const files = [];
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) {
      if (name === "test") continue;
      walk(p);
    } else if (/\.(ts|tsx)$/.test(p) && !/\.test\.tsx?$/.test(p)) {
      files.push(p);
    }
  }
};
walk(root);

// 从 OpenAPI 读取标为 deprecated: true 的路径（若存在）并合并已下线接口清单（D24）。
const forbiddenPaths = [
  "/account/activate",
  "/approvals",
  "/actions/approve",
  "/scripts/approve",
  "/actions/submit",
  "/system/roles",
  "/system/groups",
  "/system/service-accounts",
  "/system/bindings",
  "/narrowing-policies",
  "/operation-risk",
];

if (existsSync(openapiPath)) {
  const spec = readFileSync(openapiPath, "utf8");
  let currentPath = "";
  for (const line of spec.split("\n")) {
    const pm = line.match(/^  (\/api\/v1\/[^\s:]+):\s*$/);
    if (pm) {
      currentPath = pm[1].replace(/^\/api\/v1/, "");
      continue;
    }
    if (currentPath && /^\s+deprecated:\s*true\b/.test(line)) {
      const normalized = currentPath.replace(/\{[^}]+\}/g, "");
      if (normalized && !forbiddenPaths.includes(normalized)) forbiddenPaths.push(normalized);
    }
  }
}

// R1 允许使用 CodeEditor(json/yaml) 的路径白名单（脚本、SQL、配置文件/容器清单）。
const R1_CODE_EDITOR_ALLOW = [
  "config/pages/ConfigFilesPage.tsx",
  "config/sections/ContainerManifestsPane.tsx",
  "ops/pages/",
];

const problems = [];

for (const file of files) {
  const rel = relative(root, file).split(sep).join("/");
  const src = readFileSync(file, "utf8");
  const lines = src.split("\n");

  lines.forEach((line, i) => {
    const at = `src/features/${rel}:${i + 1}`;
    const trimmed = line.trim();
    if (trimmed.startsWith("//") || trimmed.startsWith("*")) return;

    // 1. R5：禁止直接调用原生时间格式化（应走 <Time /> 或 @/lib/format）。
    if (/\.(toLocaleString|toLocaleDateString|toLocaleTimeString|toISOString)\s*\(/.test(line)) {
      problems.push(`${at} 禁止直接调用原生时间格式化方法，请使用 <Time /> 或 @/lib/format（R5）`);
    }

    // 2. R1：非白名单页面禁止将 CodeEditor 设为 json/yaml 编辑模式。
    const allowedCode = R1_CODE_EDITOR_ALLOW.some((p) => rel.startsWith(p));
    // DESIGN 5.15、8.10 R1 的原始请求体例外。只移除该编辑器的固定 JSON 属性，同行其余内容照常检查。
    const editorLine = rel === "apps/apiStep/rawJson/RawJson.tsx"
      ? line.replace(/(<CodeEditor(?=\s)[^>]*?\s)language="json"(?=\s|\/?>)/g, "$1")
      : line;
    if (!allowedCode && /<CodeEditor\b[^>]*language=\{?["'](?:json|yaml)["']\}?/.test(editorLine)) {
      problems.push(`${at} 禁止在表单中手写 JSON/YAML 编辑器，请使用结构化控件（R1）`);
    }

    // 3. 禁止调用已下线或 OpenAPI deprecated 接口。
    for (const fp of forbiddenPaths) {
      const rx = new RegExp(`["'\`][^"'\`]*${fp.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?:[/"'\`?]|$)`);
      if (rx.test(line)) {
        problems.push(`${at} 禁止调用已废弃或下线接口路径 ${fp}（A04 / D24）`);
      }
    }

    // 4. W08：禁止业务模块自建状态色板函数/表（请统一使用 @/lib/status 与 <Status>）。
    if (/\bexport\s+(?:function\s+\w+Tone\s*\(|const\s+(?:\w+Tone|[A-Z0-9_]+_TONE)\b)/.test(line) || /\bfunction\s+\w+StatusTone\s*\(/.test(line)) {
      problems.push(`${at} 禁止在业务模块自建状态色板，请统一使用 @/lib/status 与 <Status>（W08）`);
    }

    // 5. W08：禁止界面消息字典用 `[x] ?? x` 直接回退原始英文码，请改用 labelOf / <Status>。
    if (rel.endsWith(".tsx") && /\b[A-Z][A-Za-z0-9_.]*\[([a-zA-Z0-9_.]+)\]\s*\?\?\s*\1\b/.test(line)) {
      problems.push(`${at} 禁止界面字典直接 [x] ?? x 回退原始枚举码，请使用 labelOf 或 <Status>（W08）`);
    }
  });
}

if (problems.length) {
  console.error(problems.join("\n"));
  console.error(`前端规则检查未通过：${problems.length} 处`);
  process.exit(1);
}
console.log(`前端规则检查通过（R1 / R5 / D24 / W08）：${files.length} 个业务文件`);
