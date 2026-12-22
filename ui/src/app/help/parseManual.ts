// 离线用户手册解析器：直接读取仓库内 docs/用户手册.md，确保网页版（/console/help）与离线文档同源一致。
// 纯 TypeScript 词法解析，不引入外部 Markdown 库，不输出任何原始 HTML，避免 XSS 与外链风险。
import { manualRaw } from "@/i18n/zh-CN/manual";
import { allPages, type NavScope } from "../nav";

export type InlineNode =
  | { type: "text"; text: string }
  | { type: "strong"; children: InlineNode[] }
  | { type: "code"; text: string }
  | { type: "link"; label: string; href: string };

export interface ManualListItem {
  content: InlineNode[];
  children?: ManualListItem[];
}

export type ManualBlock =
  | { type: "paragraph"; content: InlineNode[] }
  | { type: "subheading"; text: string }
  | { type: "blockquote"; content: InlineNode[] }
  | { type: "list"; ordered: boolean; items: ManualListItem[] }
  | { type: "table"; headers: InlineNode[][]; rows: InlineNode[][][] }
  | { type: "code"; lang: string; text: string };

export interface ManualSection {
  id: string;
  groupId: string;
  groupTitle: string;
  title: string;
  navKey?: string;
  scope?: NavScope;
  routePath?: string;
  aliases: string[];
  blocks: ManualBlock[];
  plainText: string;
}

export interface ManualGroup {
  id: string;
  title: string;
  intro?: string;
  sections: ManualSection[];
}

export interface ManualDoc {
  title: string;
  intro: string;
  groups: ManualGroup[];
  sections: ManualSection[];
}

export interface FilteredManualGroup {
  group: ManualGroup;
  sections: { section: ManualSection; hitCount: number }[];
}

const navByLabel = new Map(
  allPages().map((p) => [
    p.label,
    {
      key: p.key,
      scope: p.group.scope,
      routePath:
        p.group.scope === "platform"
          ? `/console/admin/${p.item?.path ?? ""}`
          : `/console/env/{env}/${p.item?.path ?? p.group.path ?? ""}`,
      aliases: p.aliases,
    },
  ]),
);

/** 解析行内格式：**加粗**、`代码`、[文本](目标)。不解析原始 HTML。 */
export function parseInline(raw: string): InlineNode[] {
  const nodes: InlineNode[] = [];
  let i = 0;
  let buf = "";

  const flush = () => {
    if (buf) {
      nodes.push({ type: "text", text: buf });
      buf = "";
    }
  };

  while (i < raw.length) {
    const ch = raw[i];
    if (ch === "`") {
      const end = raw.indexOf("`", i + 1);
      if (end > i + 1) {
        flush();
        nodes.push({ type: "code", text: raw.slice(i + 1, end) });
        i = end + 1;
        continue;
      }
    }
    if (ch === "*" && raw[i + 1] === "*") {
      const end = raw.indexOf("**", i + 2);
      if (end > i + 2) {
        flush();
        nodes.push({ type: "strong", children: parseInline(raw.slice(i + 2, end)) });
        i = end + 2;
        continue;
      }
    }
    if (ch === "[") {
      const closeBracket = raw.indexOf("]", i + 1);
      if (closeBracket > i + 1 && raw[closeBracket + 1] === "(") {
        const closeParen = raw.indexOf(")", closeBracket + 2);
        if (closeParen > closeBracket + 2) {
          flush();
          nodes.push({
            type: "link",
            label: raw.slice(i + 1, closeBracket),
            href: raw.slice(closeBracket + 2, closeParen).trim(),
          });
          i = closeParen + 1;
          continue;
        }
      }
    }
    buf += ch;
    i += 1;
  }
  flush();
  return nodes;
}

function splitTableRow(line: string): string[] {
  const trimmed = line.trim().replace(/^\|/, "").replace(/\|$/, "");
  return trimmed.split("|").map((cell) => cell.trim());
}

function isTableSeparator(line: string): boolean {
  const trimmed = line.trim();
  if (!trimmed.includes("|")) return false;
  return /^\|?[\s:|-]+\|?$/.test(trimmed) && trimmed.includes("---");
}

function parseBlocks(lines: string[]): ManualBlock[] {
  const blocks: ManualBlock[] = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    const trimmed = line.trim();

    if (!trimmed || trimmed === "---") {
      i += 1;
      continue;
    }

    // 围栏代码块
    if (trimmed.startsWith("```")) {
      const lang = trimmed.slice(3).trim();
      const codeLines: string[] = [];
      i += 1;
      while (i < lines.length && !lines[i].trim().startsWith("```")) {
        codeLines.push(lines[i]);
        i += 1;
      }
      if (i < lines.length) i += 1;
      blocks.push({ type: "code", lang, text: codeLines.join("\n") });
      continue;
    }

    // 四级小节标题
    if (trimmed.startsWith("#### ")) {
      blocks.push({ type: "subheading", text: trimmed.slice(5).trim() });
      i += 1;
      continue;
    }

    // 引用块
    if (trimmed.startsWith("> ")) {
      const quoteLines: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith("> ")) {
        quoteLines.push(lines[i].trim().slice(2).trim());
        i += 1;
      }
      blocks.push({ type: "blockquote", content: parseInline(quoteLines.join(" ")) });
      continue;
    }

    // 表格
    if (trimmed.startsWith("|") && i + 1 < lines.length && isTableSeparator(lines[i + 1])) {
      const headers = splitTableRow(lines[i]).map((cell) => parseInline(cell));
      i += 2;
      const rows: InlineNode[][][] = [];
      while (i < lines.length && lines[i].trim().startsWith("|")) {
        rows.push(splitTableRow(lines[i]).map((cell) => parseInline(cell)));
        i += 1;
      }
      blocks.push({ type: "table", headers, rows });
      continue;
    }

    // 无序或有序列表（支持两级缩进子列表）
    const topListMatch = line.match(/^(- |\d+\. )(.*)$/);
    if (topListMatch) {
      const ordered = !topListMatch[1].startsWith("-");
      const items: ManualListItem[] = [];
      while (i < lines.length) {
        const cur = lines[i];
        const mTop = ordered ? cur.match(/^\d+\. (.*)$/) : cur.match(/^- (.*)$/);
        if (mTop) {
          items.push({ content: parseInline(mTop[1].trim()) });
          i += 1;
          continue;
        }
        const mSub = cur.match(/^\s{2,}(?:- |\d+\. )(.*)$/);
        if (mSub && items.length > 0) {
          const parent = items[items.length - 1];
          if (!parent.children) parent.children = [];
          parent.children.push({ content: parseInline(mSub[1].trim()) });
          i += 1;
          continue;
        }
        break;
      }
      blocks.push({ type: "list", ordered, items });
      continue;
    }

    // 普通段落
    const paraLines: string[] = [trimmed];
    i += 1;
    while (i < lines.length) {
      const next = lines[i].trim();
      if (
        !next ||
        next === "---" ||
        next.startsWith("```") ||
        next.startsWith("#### ") ||
        next.startsWith("> ") ||
        next.startsWith("|") ||
        /^(- |\d+\. )/.test(lines[i])
      ) {
        break;
      }
      paraLines.push(next);
      i += 1;
    }
    blocks.push({ type: "paragraph", content: parseInline(paraLines.join(" ")) });
  }

  return blocks;
}

function stripMarkdown(raw: string): string {
  return raw
    .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
    .replace(/[`*_>#|]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

export function parseManualMarkdown(source: string): ManualDoc {
  const lines = source.replace(/\r\n/g, "\n").split("\n");
  let title = "";
  const introLines: string[] = [];
  const groups: ManualGroup[] = [];
  const allSections: ManualSection[] = [];

  let currentGroup: ManualGroup | null = null;
  let currentGroupIntroLines: string[] = [];
  let currentSecTitle: string | null = null;
  let currentSecLines: string[] = [];
  let secCounter = 0;

  const flushSection = () => {
    if (!currentGroup || !currentSecTitle) return;
    const navMeta = navByLabel.get(currentSecTitle);
    const id = navMeta ? navMeta.key : `sec-${secCounter}`;
    secCounter += 1;
    const rawBody = currentSecLines.join("\n");
    const section: ManualSection = {
      id,
      groupId: currentGroup.id,
      groupTitle: currentGroup.title,
      title: currentSecTitle,
      navKey: navMeta?.key,
      scope: navMeta?.scope,
      routePath: navMeta?.routePath,
      aliases: navMeta?.aliases ?? [],
      blocks: parseBlocks(currentSecLines),
      plainText: `${currentGroup.title} ${currentSecTitle} ${(navMeta?.aliases ?? []).join(" ")} ${stripMarkdown(rawBody)}`,
    };
    currentGroup.sections.push(section);
    allSections.push(section);
    currentSecTitle = null;
    currentSecLines = [];
  };

  const flushGroupIntro = () => {
    if (!currentGroup || currentGroupIntroLines.length === 0) return;
    const text = currentGroupIntroLines
      .map((l) => l.trim().replace(/^>\s*/, ""))
      .filter(Boolean)
      .join(" ");
    if (text) currentGroup.intro = text;
    currentGroupIntroLines = [];
  };

  for (const line of lines) {
    if (line.startsWith("# ") && !title) {
      title = line.slice(2).trim();
      continue;
    }
    if (line.startsWith("## ")) {
      flushSection();
      flushGroupIntro();
      const groupTitle = line.slice(3).trim();
      currentGroup = {
        id: `grp-${groups.length}`,
        title: groupTitle,
        sections: [],
      };
      groups.push(currentGroup);
      continue;
    }
    if (line.startsWith("### ")) {
      flushSection();
      flushGroupIntro();
      if (!currentGroup) {
        currentGroup = { id: `grp-${groups.length}`, title: title || "manual", sections: [] };
        groups.push(currentGroup);
      }
      currentSecTitle = line.slice(4).trim();
      currentSecLines = [];
      continue;
    }
    if (!currentGroup) {
      const trimmed = line.trim();
      if (trimmed.startsWith("> ")) introLines.push(trimmed.slice(2).trim());
      continue;
    }
    if (currentSecTitle) {
      currentSecLines.push(line);
    } else if (line.trim() && line.trim() !== "---") {
      currentGroupIntroLines.push(line);
    }
  }

  flushSection();
  flushGroupIntro();

  return {
    title,
    intro: introLines.join(" "),
    groups,
    sections: allSections,
  };
}

function countOccurrences(haystack: string, needle: string): number {
  let count = 0;
  let pos = 0;
  while (true) {
    const idx = haystack.indexOf(needle, pos);
    if (idx < 0) break;
    count += 1;
    pos = idx + needle.length;
  }
  return count;
}

export function filterManual(doc: ManualDoc, query: string): FilteredManualGroup[] {
  const tokens = query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter(Boolean);

  if (tokens.length === 0) {
    return doc.groups.map((group) => ({
      group,
      sections: group.sections.map((section) => ({ section, hitCount: 0 })),
    }));
  }

  const out: FilteredManualGroup[] = [];
  for (const group of doc.groups) {
    const matched: { section: ManualSection; hitCount: number }[] = [];
    for (const section of group.sections) {
      const lower = section.plainText.toLowerCase();
      if (!tokens.every((t) => lower.includes(t))) continue;
      const hitCount = tokens.reduce((sum, t) => sum + countOccurrences(lower, t), 0);
      matched.push({ section, hitCount });
    }
    if (matched.length > 0) out.push({ group, sections: matched });
  }
  return out;
}

export function resolveSectionByRef(doc: ManualDoc, ref: string | null | undefined): ManualSection | undefined {
  if (!ref) return undefined;
  const cleaned = ref.replace(/^#/, "").trim();
  if (!cleaned) return undefined;
  return (
    doc.sections.find((s) => s.id === cleaned) ??
    doc.sections.find((s) => s.title === cleaned) ??
    doc.sections.find((s) => s.navKey === cleaned)
  );
}

export const MANUAL_RAW = manualRaw;
export const MANUAL_DOC: ManualDoc = parseManualMarkdown(manualRaw);
