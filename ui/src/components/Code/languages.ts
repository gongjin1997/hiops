// 语言支持：Shell、Python、YAML、JSON、SQL（PostgreSQL 方言）。JSON 和 YAML 的语法错误画波浪线。
import type { Extension } from "@codemirror/state";
import { StreamLanguage, syntaxTree } from "@codemirror/language";
import { linter, type Diagnostic } from "@codemirror/lint";
import { json, jsonParseLinter } from "@codemirror/lang-json";
import { yaml } from "@codemirror/lang-yaml";
import { sql, PostgreSQL } from "@codemirror/lang-sql";
import { python } from "@codemirror/lang-python";
import { shell } from "@codemirror/legacy-modes/mode/shell";

export type CodeLanguage = "shell" | "python" | "yaml" | "json" | "sql" | "text";

const treeErrors = (message: string) =>
  linter((view) => {
    const out: Diagnostic[] = [];
    syntaxTree(view.state).iterate({
      enter: (n) => {
        if (n.type.isError) out.push({ from: n.from, to: Math.max(n.to, n.from + 1), severity: "error", message });
      },
    });
    return out;
  });

export function languageExtension(lang: CodeLanguage, syntaxErrorText: string): Extension[] {
  switch (lang) {
    case "json":
      return [json(), linter(jsonParseLinter())];
    case "yaml":
      return [yaml(), treeErrors(syntaxErrorText)];
    case "sql":
      return [sql({ dialect: PostgreSQL })];
    case "python":
      return [python()];
    case "shell":
      return [StreamLanguage.define(shell)];
    default:
      return [];
  }
}
