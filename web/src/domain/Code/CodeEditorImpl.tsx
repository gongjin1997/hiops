// CodeMirror 6 编辑器的实现（懒加载分块）。不依赖 blob Worker，满足 CSP（DESIGN.md「代码与日志」「安全约束」）。
import { useEffect, useRef } from 'react'
import { EditorState, type Extension } from '@codemirror/state'
import {
  EditorView,
  keymap,
  lineNumbers,
  highlightActiveLine,
  highlightActiveLineGutter,
  placeholder as cmPlaceholder,
  drawSelection,
} from '@codemirror/view'
import { defaultKeymap, history, historyKeymap, indentWithTab } from '@codemirror/commands'
import { searchKeymap, highlightSelectionMatches, search } from '@codemirror/search'
import { bracketMatching, indentOnInput } from '@codemirror/language'
import { lintGutter } from '@codemirror/lint'
import { msg } from '@/i18n'
import { hiEditorTheme, hiHighlight } from './theme'
import { languageExtension, type CodeLanguage } from './languages'

export interface CodeEditorImplProps {
  value: string
  onChange?: (v: string) => void
  language: CodeLanguage
  readOnly?: boolean
  placeholder?: string
  ariaLabel: string
  minHeight: number
  onSave?: () => void
}

export default function CodeEditorImpl({
  value,
  onChange,
  language,
  readOnly,
  placeholder,
  ariaLabel,
  minHeight,
  onSave,
}: CodeEditorImplProps) {
  const host = useRef<HTMLDivElement>(null)
  const view = useRef<EditorView | null>(null)
  const onChangeRef = useRef(onChange)
  const onSaveRef = useRef(onSave)
  onChangeRef.current = onChange
  onSaveRef.current = onSave

  useEffect(() => {
    if (!host.current) return
    const exts: Extension[] = [
      lineNumbers(),
      highlightActiveLineGutter(),
      drawSelection(),
      highlightActiveLine(),
      history(),
      search({ top: true }),
      highlightSelectionMatches(),
      bracketMatching(),
      indentOnInput(),
      keymap.of([
        {
          key: 'Mod-s',
          preventDefault: true,
          run: () => {
            onSaveRef.current?.()
            return true
          },
        },
        ...defaultKeymap,
        ...historyKeymap,
        ...searchKeymap,
        indentWithTab,
      ]),
      hiEditorTheme(!!readOnly),
      hiHighlight,
      ...languageExtension(language, msg.common.syntaxError),
      lintGutter(),
      EditorView.lineWrapping,
      EditorState.readOnly.of(!!readOnly),
      EditorView.editable.of(!readOnly),
      EditorView.contentAttributes.of({ 'aria-label': ariaLabel }),
      EditorView.theme({ '.cm-scroller': { minHeight: `${minHeight}px` } }),
      EditorView.updateListener.of((u) => {
        if (u.docChanged) onChangeRef.current?.(u.state.doc.toString())
      }),
    ]
    if (placeholder) exts.push(cmPlaceholder(placeholder))
    const v = new EditorView({
      state: EditorState.create({ doc: value, extensions: exts }),
      parent: host.current,
    })
    view.current = v
    return () => {
      v.destroy()
      view.current = null
    }
    // 语言、只读切换时重建；value 由下面的 effect 同步
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [language, readOnly])

  useEffect(() => {
    const v = view.current
    if (!v) return
    const cur = v.state.doc.toString()
    if (cur !== value) v.dispatch({ changes: { from: 0, to: cur.length, insert: value } })
  }, [value])

  return <div ref={host} style={{ height: '100%' }} />
}
