import { EditorView } from '@codemirror/view'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import CodeEditorImpl from '../CodeEditorImpl'

afterEach(cleanup)

it('只读脚本切换时 CodeMirror 能测量光标，保留最新文本', () => {
  const props = {
    language: 'shell',
    ariaLabel: '脚本内容',
    minHeight: 120,
    readOnly: true,
  } as const
  const { rerender } = render(<CodeEditorImpl {...props} value="echo first" />)
  const view = EditorView.findFromDOM(screen.getByLabelText('脚本内容'))!
  expect(() => view.coordsAtPos(2)).not.toThrow()
  rerender(<CodeEditorImpl {...props} value={'echo second\necho done'} />)
  expect(view.state.doc.toString()).toBe('echo second\necho done')
  expect(() => view.coordsAtPos(14)).not.toThrow()
})
