// 对比（DESIGN.md「代码与日志」）：宽度 ≥ 1200 时左右对比，更窄时上下对比；新增行成功浅底，删除行错误浅底；默认折叠没有变化的段落。
import { useEffect, useRef } from 'react'
import { EditorState } from '@codemirror/state'
import { EditorView, lineNumbers } from '@codemirror/view'
import { MergeView, unifiedMergeView } from '@codemirror/merge'
import { cssVar, FONT } from '@/lib/palette'
import { hiEditorTheme, hiHighlight } from './theme'
import { languageExtension, type CodeLanguage } from './languages'

const diffTheme = EditorView.theme({
  '.cm-changedLine, .cm-insertedLine': { backgroundColor: `${cssVar('success-soft')} !important` },
  '.cm-deletedChunk, .cm-deletedLine': {
    backgroundColor: `${cssVar('destructive-soft')} !important`,
  },
  '.cm-changedText': {
    background: 'none !important',
    textDecoration: `underline ${cssVar('success-dot')}`,
  },
  '.cm-collapsedLines': {
    backgroundColor: cssVar('accent'),
    color: cssVar('muted-foreground'),
    fontFamily: FONT,
  },
})

export default function DiffViewerImpl({
  before,
  after,
  language,
  sideBySide,
}: {
  before: string
  after: string
  language: CodeLanguage
  sideBySide: boolean
}) {
  const host = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!host.current) return
    const base = [
      lineNumbers(),
      hiEditorTheme(true),
      hiHighlight,
      diffTheme,
      ...languageExtension(language, ''),
      EditorState.readOnly.of(true),
      EditorView.editable.of(false),
    ]
    if (sideBySide) {
      const mv = new MergeView({
        a: { doc: before, extensions: base },
        b: { doc: after, extensions: base },
        parent: host.current,
        collapseUnchanged: { margin: 3, minSize: 6 },
        highlightChanges: true,
        gutter: true,
      })
      return () => mv.destroy()
    }
    const v = new EditorView({
      state: EditorState.create({
        doc: after,
        extensions: [
          ...base,
          unifiedMergeView({
            original: before,
            mergeControls: false,
            collapseUnchanged: { margin: 3, minSize: 6 },
          }),
        ],
      }),
      parent: host.current,
    })
    return () => v.destroy()
  }, [before, after, language, sideBySide])
  return <div ref={host} style={{ height: '100%', overflow: 'auto' }} />
}
