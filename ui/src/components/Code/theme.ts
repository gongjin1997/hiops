// CodeMirror 的浅色主题（DESIGN.md 5.28）：取值都来自令牌。
import { EditorView } from "@codemirror/view";
import { HighlightStyle, syntaxHighlighting } from "@codemirror/language";
import { tags as t } from "@lezer/highlight";
import { cssVar } from "@/design/tokens";

export const hiEditorTheme = (readOnly: boolean) =>
  EditorView.theme({
    "&": { fontFamily: cssVar("font-family-code"), fontSize: cssVar("font-size-label"), height: "100%", backgroundColor: "transparent" },
    "&.cm-focused": { outline: "none" },
    ".cm-scroller": { fontFamily: cssVar("font-family-code"), lineHeight: cssVar("line-height-label") },
    ".cm-content": { padding: "8px 0", caretColor: cssVar("color-text") },
    ".cm-gutters": { backgroundColor: readOnly ? cssVar("color-fill-1") : cssVar("color-bg-container"), border: "none", color: cssVar("color-text-tertiary") },
    ".cm-lineNumbers .cm-gutterElement": { minWidth: "44px", paddingRight: "12px", textAlign: "right" },
    ".cm-activeLine": { backgroundColor: readOnly ? "transparent" : cssVar("color-fill-1") },
    ".cm-activeLineGutter": { backgroundColor: "transparent", color: cssVar("color-text-secondary") },
    ".cm-selectionBackground, &.cm-focused .cm-selectionBackground, ::selection": { backgroundColor: `${cssVar("color-fill-selected")} !important` },
    ".cm-searchMatch": { backgroundColor: cssVar("color-highlight") },
    ".cm-searchMatch.cm-searchMatch-selected": { backgroundColor: cssVar("color-warning-border") },
    ".cm-placeholder": { color: cssVar("color-text-tertiary") },
    ".cm-lintRange-error": { backgroundImage: "none", textDecoration: `underline wavy ${cssVar("color-error")}` },
    ".cm-panels": { backgroundColor: cssVar("color-fill-1"), borderColor: cssVar("color-border"), color: cssVar("color-text") },
    ".cm-tooltip": { border: `1px solid ${cssVar("color-border")}`, borderRadius: cssVar("radius-sm"), backgroundColor: cssVar("color-bg-container") },
  });

export const hiHighlight = syntaxHighlighting(
  HighlightStyle.define([
    { tag: [t.keyword, t.controlKeyword, t.operatorKeyword, t.modifier, t.definitionKeyword, t.moduleKeyword], color: cssVar("code-keyword") },
    { tag: [t.string, t.special(t.string), t.regexp], color: cssVar("code-string") },
    { tag: [t.number, t.bool, t.null, t.atom], color: cssVar("code-number") },
    { tag: [t.function(t.variableName), t.function(t.propertyName), t.macroName], color: cssVar("code-function") },
    { tag: [t.typeName, t.className, t.namespace, t.propertyName, t.attributeName], color: cssVar("code-type") },
    { tag: [t.comment, t.lineComment, t.blockComment, t.docComment], color: cssVar("code-comment"), fontStyle: "normal" },
    { tag: t.invalid, color: cssVar("color-error") },
  ]),
);
