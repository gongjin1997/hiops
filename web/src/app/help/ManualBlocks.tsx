// 离线用户手册正文块渲染器：纯 React，无 dangerouslySetInnerHTML，无外部链接请求。
import { Fragment } from 'react'
import { msg } from '@/i18n'
import { Notice, Tag } from '@/kit'
import type { InlineNode, ManualBlock, ManualListItem } from './parseManual'
import s from './helpManual.module.css'

const M = msg.shell.manual

function renderInline(nodes: InlineNode[], onSelectRef: (ref: string) => void) {
  return nodes.map((node, idx) => {
    if (node.type === 'text') return <Fragment key={idx}>{node.text}</Fragment>
    if (node.type === 'code') {
      return (
        <code
          className="break-words rounded bg-muted px-1 py-0.5 font-mono text-code text-xs [overflow-wrap:anywhere]"
          key={idx}
        >
          {node.text}
        </code>
      )
    }
    if (node.type === 'strong') {
      return <strong key={idx}>{renderInline(node.children, onSelectRef)}</strong>
    }
    // 站内章节锚点：在离线帮助页内部切换章节
    if (node.href.startsWith('#')) {
      return (
        <button
          key={idx}
          type="button"
          onClick={() => onSelectRef(node.href)}
          className="rounded text-foreground underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
        >
          {node.label}
        </button>
      )
    }
    // 离线同级配套文档（如 运维手册.md / 接口文档.md / 开发指南.md）：避免浏览器内出现死链，标注离线包路径
    if (/^[^/:?#]+\.md(?:#.*)?$/i.test(node.href)) {
      const file = node.href.split('#')[0]
      return (
        <Tag key={idx} className="mx-0.5 max-w-full whitespace-normal [overflow-wrap:anywhere]">
          {M.offlineDocLabel(file)}
        </Tag>
      )
    }
    return <span key={idx}>{node.label}</span>
  })
}

function renderListItems(items: ManualListItem[], onSelectRef: (ref: string) => void) {
  return items.map((item, idx) => (
    <li key={idx}>
      <div>{renderInline(item.content, onSelectRef)}</div>
      {item.children && item.children.length > 0 && (
        <ul className={s.subList}>{renderListItems(item.children, onSelectRef)}</ul>
      )}
    </li>
  ))
}

export function ManualBlocks({
  blocks,
  onSelectRef,
}: {
  blocks: ManualBlock[]
  onSelectRef: (ref: string) => void
}) {
  return (
    <div className="flex flex-col gap-3 text-sm text-foreground">
      {blocks.map((block, idx) => {
        if (block.type === 'paragraph') {
          return (
            <p key={idx} className="m-0">
              {renderInline(block.content, onSelectRef)}
            </p>
          )
        }
        if (block.type === 'subheading') {
          return (
            <h3 key={idx} className="mx-0 mb-0 mt-2 text-base font-semibold text-foreground">
              {block.text}
            </h3>
          )
        }
        if (block.type === 'blockquote') {
          return <Notice key={idx} type="info" title={renderInline(block.content, onSelectRef)} />
        }
        if (block.type === 'code') {
          return (
            <pre
              key={idx}
              className="m-0 overflow-auto rounded border bg-muted px-4 py-3 font-mono text-xs"
            >
              <code>{block.text}</code>
            </pre>
          )
        }
        if (block.type === 'list') {
          if (block.ordered) {
            return (
              <ol key={idx} className={s.orderedList}>
                {renderListItems(block.items, onSelectRef)}
              </ol>
            )
          }
          return (
            <ul key={idx} className={s.unorderedList}>
              {renderListItems(block.items, onSelectRef)}
            </ul>
          )
        }
        return (
          <div key={idx} className="overflow-x-auto rounded-md border">
            <table className="w-full border-collapse text-13">
              <thead className="bg-muted text-left">
                <tr>
                  {block.headers.map((h, i) => (
                    <th key={i} className="border-b px-3 py-2 font-medium">
                      {renderInline(h, onSelectRef)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {block.rows.map((row, r) => (
                  <tr key={r} className="border-b last:border-0">
                    {block.headers.map((_, i) => (
                      <td key={i} className="px-3 py-2 align-top">
                        {row[i] && renderInline(row[i], onSelectRef)}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      })}
    </div>
  )
}
