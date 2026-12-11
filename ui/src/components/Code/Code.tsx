// 代码编辑、只读代码、对比、代码块（DESIGN.md 5.28）。CodeMirror 按需加载，不进主包。
import { lazy, Suspense, useEffect, useState, type ReactNode } from "react";
import { App } from "antd";
import { Copy, Maximize, Minimize } from "lucide-react";
import { msg } from "@/i18n";
import { IconButton } from "@/components/IconButton/IconButton";
import type { CodeLanguage } from "./languages";
import s from "./code.module.css";

const EditorImpl = lazy(() => import("./CodeEditorImpl"));
const DiffImpl = lazy(() => import("./DiffViewerImpl"));

export type { CodeLanguage };

const LANG_NAME: Record<CodeLanguage, string> = { shell: "Shell", python: "Python", yaml: "YAML", json: "JSON", sql: "SQL", text: "Text" };

function useCopy() {
  const { message } = App.useApp();
  return async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      void message.success(msg.common.copied);
    } catch {
      void message.error(msg.common.errors.operationFailed(0));
    }
  };
}

interface EditorProps {
  value: string;
  onChange?: (v: string) => void;
  language: CodeLanguage;
  placeholder?: string;
  ariaLabel: string;
  /** 最小高 240，可以拖高；在抽屉和编辑页里填满剩余高度 */
  minHeight?: number;
  fill?: boolean;
  onSave?: () => void;
  readOnly?: boolean;
}

function Frame({ children, readOnly, fill, language, text }: { children: ReactNode; readOnly?: boolean; fill?: boolean; language: CodeLanguage; text: string }) {
  const [full, setFull] = useState(false);
  const copy = useCopy();
  useEffect(() => {
    if (!full) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setFull(false);
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [full]);
  return (
    <div className={[s.box, readOnly ? s.readonly : "", fill ? s.fill : "", full ? s.full : ""].join(" ")}>
      <div className={s.tools}>
        <span className={s.lang}>{LANG_NAME[language]}</span>
        <IconButton size="sm" label={msg.common.copy} icon={<Copy size={14} aria-hidden />} onClick={() => void copy(text)} />
        <IconButton size="sm" label={full ? msg.common.exitFullscreen : msg.common.fullscreen} icon={full ? <Minimize size={14} aria-hidden /> : <Maximize size={14} aria-hidden />} onClick={() => setFull((v) => !v)} />
      </div>
      <div className={s.editor}>{children}</div>
    </div>
  );
}

/** 代码编辑器：Shell、Python、YAML、JSON、SQL 高亮；查找；JSON 和 YAML 的语法错误画波浪线；Ctrl / ⌘ + S 保存。 */
export function CodeEditor({ value, onChange, language, placeholder, ariaLabel, minHeight = 240, fill, onSave, readOnly }: EditorProps) {
  return (
    <Frame readOnly={readOnly} fill={fill} language={language} text={value}>
      <Suspense fallback={<div className={s.skeleton} style={{ minHeight }} />}>
        <EditorImpl value={value} onChange={onChange} language={language} readOnly={readOnly} placeholder={placeholder ?? msg.common.codePlaceholder}
          ariaLabel={ariaLabel} minHeight={minHeight} onSave={onSave} />
      </Suspense>
    </Frame>
  );
}

/** 只读代码：fill-1 底、1px color-border。 */
export function CodeViewer({ value, language, ariaLabel, minHeight = 120, fill }: { value: string; language: CodeLanguage; ariaLabel: string; minHeight?: number; fill?: boolean }) {
  return <CodeEditor value={value} language={language} ariaLabel={ariaLabel} minHeight={minHeight} fill={fill} readOnly />;
}

/** 对比：参数历史、配置文件修订、模板版本，以及保存前的“当前修改差异”。 */
export function DiffViewer({ before, after, language = "text", fill }: { before: string; after: string; language?: CodeLanguage; fill?: boolean }) {
  const [wide, setWide] = useState(() => window.matchMedia("(min-width: 1200px)").matches);
  useEffect(() => {
    const mq = window.matchMedia("(min-width: 1200px)");
    const on = () => setWide(mq.matches);
    mq.addEventListener("change", on);
    return () => mq.removeEventListener("change", on);
  }, []);
  return (
    <div className={[s.box, s.readonly, fill ? s.fill : ""].join(" ")} style={{ minHeight: 240 }}>
      <Suspense fallback={<div className={s.skeleton} />}>
        <DiffImpl before={before} after={after} language={language} sideBySide={wide} />
      </Suspense>
    </div>
  );
}

/** 代码块：命令、短片段（不用编辑器），右上角复制。 */
export function CodeBlock({ children, copyText }: { children: string; copyText?: string }) {
  const copy = useCopy();
  return (
    <pre className={s.block}>
      {children}
      <span className={s.blockCopy}>
        <IconButton size="sm" label={msg.common.copy} icon={<Copy size={14} aria-hidden />} onClick={() => void copy(copyText ?? children)} />
      </span>
    </pre>
  );
}
