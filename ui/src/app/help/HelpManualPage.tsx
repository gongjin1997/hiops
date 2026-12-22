// 离线逐菜单使用手册页（/console/help）：与 docs/用户手册.md 共用同一份正文来源。
// 采用 SplitPanel + SideList 主从布局（DESIGN.md 3.4、3.6、5.9），支持目录分组定位、实时全文与旧菜单别名搜索及手机端抽屉目录。
import { useEffect, useMemo, useRef, useState } from "react";
import { useLocation, useSearchParams } from "react-router";
import { Button, Flex, Tag, Typography } from "antd";
import { ArrowLeft, ArrowRight, RotateCcw } from "lucide-react";
import { msg } from "@/i18n";
import { EmptyState, Mono, Notice, PaneSection, SideList, SplitPanel, type SideGroup } from "@/foundation";
import { usePhone } from "@/lib/compat/useMedia";
import { filterManual, MANUAL_DOC, resolveSectionByRef } from "./parseManual";
import { ManualBlocks } from "./ManualBlocks";
import s from "./helpManual.module.css";

const M = msg.shell.manual;

function safeDecodeHash(hash: string): string | null {
  const raw = hash.startsWith("#") ? hash.slice(1) : hash;
  if (!raw) return null;
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

export function HelpManualPage() {
  const [searchParams, setSearchParams] = useSearchParams();
  const location = useLocation();
  const phone = usePhone();
  const [query, setQuery] = useState("");
  const [selectSeq, setSelectSeq] = useState(0);
  const readerRef = useRef<HTMLDivElement>(null);
  const articleRef = useRef<HTMLElement>(null);

  const filtered = useMemo(() => filterManual(MANUAL_DOC, query), [query]);
  const visibleSections = useMemo(
    () => filtered.flatMap((fg) => fg.sections.map((x) => x.section)),
    [filtered],
  );

  const requestedRef = searchParams.get("section") ?? safeDecodeHash(location.hash);
  const resolved = useMemo(() => resolveSectionByRef(MANUAL_DOC, requestedRef), [requestedRef]);

  const activeSection = useMemo(() => {
    if (resolved && visibleSections.some((sec) => sec.id === resolved.id)) return resolved;
    return visibleSections[0] ?? MANUAL_DOC.sections[0];
  }, [resolved, visibleSections]);

  const activeGroup = useMemo(
    () => MANUAL_DOC.groups.find((g) => g.id === activeSection?.groupId),
    [activeSection],
  );

  const selectSection = (id: string) => {
    setSelectSeq((n) => n + 1);
    const next = new URLSearchParams(searchParams);
    next.set("section", id);
    setSearchParams(next, { replace: true });
  };

  const handleSelectRef = (ref: string) => {
    const target = resolveSectionByRef(MANUAL_DOC, ref);
    if (target) {
      if (query.trim()) setQuery("");
      selectSection(target.id);
    }
  };

  useEffect(() => {
    if (readerRef.current) readerRef.current.scrollTop = 0;
  }, [activeSection?.id, selectSeq]);

  useEffect(() => {
    if (selectSeq === 0 || !phone) return;
    const focusArticle = () => {
      if (typeof articleRef.current?.scrollIntoView === "function") {
        articleRef.current.scrollIntoView({ block: "start" });
      }
      articleRef.current?.focus({ preventScroll: true });
    };
    focusArticle();
    const frame = window.requestAnimationFrame(focusArticle);
    return () => window.cancelAnimationFrame(frame);
  }, [selectSeq, phone]);

  const activeIndex = activeSection ? visibleSections.findIndex((sec) => sec.id === activeSection.id) : -1;
  const prevSection = activeIndex > 0 ? visibleSections[activeIndex - 1] : undefined;
  const nextSection = activeIndex >= 0 && activeIndex < visibleSections.length - 1 ? visibleSections[activeIndex + 1] : undefined;

  const sideGroups: SideGroup[] = useMemo(
    () =>
      filtered.map((fg) => ({
        label: fg.group.title,
        items: fg.sections.map(({ section, hitCount }) => ({
          key: section.id,
          label: section.title,
          hint: section.aliases.length > 0 && query.trim() ? section.aliases.join(" / ") : undefined,
          count: hitCount > 0 ? hitCount : undefined,
          title: section.title,
        })),
      })),
    [filtered, query],
  );

  const side = (
    <SideList
      label={M.tocLabel}
      search={{
        value: query,
        onChange: setQuery,
        placeholder: M.searchPlaceholder,
      }}
      groups={sideGroups}
      selected={activeSection?.id}
      onSelect={selectSection}
      empty={M.emptySearch}
    />
  );

  return (
    <SplitPanel side={side}>
      <div ref={readerRef} className={s.reader} data-manual-reader>
        <PaneSection>
          <div className={s.banner}>
            <Typography.Text type="secondary" className={s.intro}>
              {M.intro}
            </Typography.Text>
            {query.trim() ? (
              <Flex align="center" gap={8} wrap="wrap">
                <Tag>{M.searchResultSummary(visibleSections.length, MANUAL_DOC.sections.length)}</Tag>
                <Button size="small" icon={<RotateCcw size={14} aria-hidden />} onClick={() => setQuery("")}>
                  {M.clearSearch}
                </Button>
              </Flex>
            ) : null}
          </div>

          {visibleSections.length === 0 ? (
            <EmptyState
              title={M.emptySearch}
              description={M.emptySearchHint}
              action={
                <Button onClick={() => setQuery("")}>{M.clearSearch}</Button>
              }
            />
          ) : activeSection ? (
            <article ref={articleRef} tabIndex={-1} className={s.article} aria-label={activeSection.title}>
              <header className={s.articleHead}>
                <Flex align="center" gap={8} wrap="wrap">
                  <Tag>{activeSection.groupTitle}</Tag>
                  {activeSection.scope ? (
                    <Tag>{activeSection.scope === "platform" ? M.scopePlatform : M.scopeEnv}</Tag>
                  ) : null}
                  {activeSection.routePath ? (
                    <span className={s.routePath}>
                      <Mono>{activeSection.routePath}</Mono>
                    </span>
                  ) : null}
                </Flex>
                <h2 className={s.sectionHeading}>{activeSection.title}</h2>
                {activeSection.aliases.length > 0 ? (
                  <Typography.Text type="secondary" className={s.aliases}>
                    {M.aliasesLine(activeSection.aliases)}
                  </Typography.Text>
                ) : null}
                {activeGroup?.intro ? <Notice type="info" title={activeGroup.intro} /> : null}
              </header>

              <ManualBlocks blocks={activeSection.blocks} onSelectRef={handleSelectRef} />

              <footer className={s.articleFoot}>
                <Typography.Text type="secondary" className={s.offlineHint}>
                  {M.offlineHint}
                </Typography.Text>
                <Flex className={s.chapterLinks} gap={8} wrap="wrap">
                  {prevSection ? (
                    <Button
                      icon={<ArrowLeft size={14} aria-hidden />}
                      onClick={() => selectSection(prevSection.id)}
                    >
                      {M.prevSection(prevSection.title)}
                    </Button>
                  ) : null}
                  {nextSection ? (
                    <Button
                      icon={<ArrowRight size={14} aria-hidden />}
                      iconPlacement="end"
                      onClick={() => selectSection(nextSection.id)}
                    >
                      {M.nextSection(nextSection.title)}
                    </Button>
                  ) : null}
                </Flex>
              </footer>
            </article>
          ) : null}
        </PaneSection>
      </div>
    </SplitPanel>
  );
}
