// 离线用户手册正文块渲染器：纯 React + Ant Design 6 + 令牌样式，无 dangerouslySetInnerHTML，无外部链接请求。
import { Fragment } from "react";
import { Table, Tag, Typography } from "antd";
import { msg } from "@/i18n";
import { Notice } from "@/foundation";
import type { InlineNode, ManualBlock, ManualListItem } from "./parseManual";
import s from "./helpManual.module.css";

const M = msg.shell.manual;

function renderInline(nodes: InlineNode[], onSelectRef: (ref: string) => void) {
  return nodes.map((node, idx) => {
    if (node.type === "text") return <Fragment key={idx}>{node.text}</Fragment>;
    if (node.type === "code") {
      return (
        <Typography.Text key={idx} code className={s.inlineCode}>
          {node.text}
        </Typography.Text>
      );
    }
    if (node.type === "strong") {
      return <strong key={idx}>{renderInline(node.children, onSelectRef)}</strong>;
    }
    // 站内章节锚点：在离线帮助页内部切换章节
    if (node.href.startsWith("#")) {
      return (
        <Typography.Link key={idx} onClick={() => onSelectRef(node.href)}>
          {node.label}
        </Typography.Link>
      );
    }
    // 离线同级配套文档（如 运维手册.md / 接口文档.md / 开发指南.md）：避免浏览器内出现死链，标注离线包路径
    if (/^[^/:?#]+\.md(?:#.*)?$/i.test(node.href)) {
      const file = node.href.split("#")[0];
      return (
        <Tag key={idx} className={s.docTag}>
          {M.offlineDocLabel(file)}
        </Tag>
      );
    }
    return <span key={idx}>{node.label}</span>;
  });
}

function renderListItems(items: ManualListItem[], onSelectRef: (ref: string) => void) {
  return items.map((item, idx) => (
    <li key={idx} className={s.listItem}>
      <div>{renderInline(item.content, onSelectRef)}</div>
      {item.children && item.children.length > 0 && (
        <ul className={s.subList}>{renderListItems(item.children, onSelectRef)}</ul>
      )}
    </li>
  ));
}

export function ManualBlocks({
  blocks,
  onSelectRef,
}: {
  blocks: ManualBlock[];
  onSelectRef: (ref: string) => void;
}) {
  return (
    <div className={s.blocks}>
      {blocks.map((block, idx) => {
        if (block.type === "paragraph") {
          return (
            <p key={idx} className={s.paragraph}>
              {renderInline(block.content, onSelectRef)}
            </p>
          );
        }
        if (block.type === "subheading") {
          return (
            <h3 key={idx} className={s.subheading}>
              {block.text}
            </h3>
          );
        }
        if (block.type === "blockquote") {
          return (
            <Notice key={idx} type="info" title={renderInline(block.content, onSelectRef)} />
          );
        }
        if (block.type === "code") {
          return (
            <pre key={idx} className={s.codeBlock}>
              <code>{block.text}</code>
            </pre>
          );
        }
        if (block.type === "list") {
          if (block.ordered) {
            return (
              <ol key={idx} className={s.orderedList}>
                {renderListItems(block.items, onSelectRef)}
              </ol>
            );
          }
          return (
            <ul key={idx} className={s.unorderedList}>
              {renderListItems(block.items, onSelectRef)}
            </ul>
          );
        }
        const columns = block.headers.map((headerNodes, colIdx) => ({
          title: renderInline(headerNodes, onSelectRef),
          dataIndex: `c${colIdx}`,
          key: `c${colIdx}`,
          render: (cellNodes: InlineNode[] | undefined) =>
            cellNodes ? renderInline(cellNodes, onSelectRef) : null,
        }));
        const dataSource = block.rows.map((row, rowIdx) => {
          const rec: Record<string, unknown> = { key: `${idx}-${rowIdx}` };
          row.forEach((cell, colIdx) => {
            rec[`c${colIdx}`] = cell;
          });
          return rec;
        });
        return (
          <div key={idx} className={s.tableWrap}>
            <Table
              size="small"
              pagination={false}
              columns={columns}
              dataSource={dataSource}
              scroll={{ x: "max-content" }}
            />
          </div>
        );
      })}
    </div>
  );
}
