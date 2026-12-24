// CodeMirror 的浅色主题（DESIGN.md「代码与日志」）：取值都来自令牌。
import { EditorView } from '@codemirror/view'
import { HighlightStyle, syntaxHighlighting } from '@codemirror/language'
import { tags as t } from '@lezer/highlight'
import { cssVar, FONT_MONO } from '@/lib/palette'

export const hiEditorTheme = (readOnly: boolean) =>
  EditorView.theme({
    '&': {
      fontFamily: FONT_MONO,
      fontSize: '13px',
      height: '100%',
      backgroundColor: 'transparent',
    },
    '&.cm-focused': { outline: 'none' },
    '.cm-scroller': { fontFamily: FONT_MONO, lineHeight: '20px' },
    '.cm-content': { padding: '8px 0', caretColor: cssVar('foreground') },
    '.cm-gutters': {
      backgroundColor: readOnly ? cssVar('muted') : cssVar('card'),
      border: 'none',
      color: cssVar('muted-foreground'),
    },
    '.cm-lineNumbers .cm-gutterElement': {
      minWidth: '44px',
      paddingRight: '12px',
      textAlign: 'right',
    },
    '.cm-activeLine': { backgroundColor: readOnly ? 'transparent' : cssVar('muted') },
    '.cm-activeLineGutter': { backgroundColor: 'transparent', color: cssVar('muted-foreground') },
    '.cm-selectionBackground, &.cm-focused .cm-selectionBackground, ::selection': {
      backgroundColor: `${cssVar('code-selection')} !important`,
    },
    '.cm-searchMatch': { backgroundColor: cssVar('code-match') },
    '.cm-searchMatch.cm-searchMatch-selected': { backgroundColor: cssVar('warning-dot') },
    '.cm-placeholder': { color: cssVar('muted-foreground') },
    '.cm-lintRange-error': {
      backgroundImage: 'none',
      textDecoration: `underline wavy ${cssVar('destructive')}`,
    },
    '.cm-panels': {
      backgroundColor: cssVar('muted'),
      borderColor: cssVar('border'),
      color: cssVar('foreground'),
    },
    '.cm-tooltip': {
      border: `1px solid ${cssVar('border')}`,
      borderRadius: '6px',
      backgroundColor: cssVar('card'),
    },
  })

export const hiHighlight = syntaxHighlighting(
  HighlightStyle.define([
    {
      tag: [
        t.keyword,
        t.controlKeyword,
        t.operatorKeyword,
        t.modifier,
        t.definitionKeyword,
        t.moduleKeyword,
      ],
      color: cssVar('code-keyword'),
    },
    { tag: [t.string, t.special(t.string), t.regexp], color: cssVar('code-string') },
    { tag: [t.number, t.bool, t.null, t.atom], color: cssVar('code-number') },
    {
      tag: [t.function(t.variableName), t.function(t.propertyName), t.macroName],
      color: cssVar('code-function'),
    },
    {
      tag: [t.typeName, t.className, t.namespace, t.propertyName, t.attributeName],
      color: cssVar('code-type'),
    },
    {
      tag: [t.comment, t.lineComment, t.blockComment, t.docComment],
      color: cssVar('code-comment'),
      fontStyle: 'normal',
    },
    { tag: t.invalid, color: cssVar('destructive') },
  ]),
)
