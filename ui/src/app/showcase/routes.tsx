// 组件总览页（DESIGN.md 10.3、18 号设计稿）：对照设计稿检查令牌和组件。不进导航。
import { useMemo, useState, type Key } from "react";
import { useSearchParams } from "react-router";
import { App, Button, Checkbox, Col, Flex, Input, InputNumber, List, Pagination, Radio, Row, Segmented, Select, Steps, Switch, Tag, Timeline, Typography } from "antd";
import { AlertCircle, CircleCheck, Columns3Cog, Download, Hexagon, MoreHorizontal, Plus, RefreshCw, Rows3, Trash2, Upload } from "lucide-react";
import { msg } from "@/i18n";
import { tokens, cssVar, type TokenName } from "@/design/tokens";
import { StepTree } from "@/components/StepTree/StepTree";
import { CodeEditor, CodeViewer } from "@/components/Code/Code";
import { LogViewer, toLogLines } from "@/components/Log/LogViewer";
import { HexGrid, HexLegend, type HexGroup, type HexMode } from "@/components/Hex/HexGrid";
import { Sparkline } from "@/components/Chart/MiniCharts";
import { EnvClassTag } from "../shell/EnvSwitcher";
import { usePageCrumbs } from "@/lib/page/meta";
import { useMe } from "@/lib/auth";
import { ChartShowcase, FeedbackOverlays, FileAndPickDemo, FormatsDemo, HexRefreshDemo, HexTiersDemo, LogoShowcase, SideTreeDemo } from "./ShowcaseExtras";
import s from "./showcase.module.css";
import { CheckList, type Column, DataTable, DescriptionList, EmptyState, ErrorState, Field, ForbiddenState, FormGroup, Hint, IconButton, LOADED, NameLink, NoMatchState, Notice, OptionCards, PageLoading, Panel, PaneFill, PaneSection, RemoteSelect, RowActions, rowExpansion, SectionNav, SectionTitle, SegmentBar, SideList, SplitPanel, StageBar, StatRow, StatTile, StatusDot, StatusTag, SubTabs, TimeRangeFilter, Trend } from "@/foundation";

const T = msg.showcase;
const SW: TokenName[] = [
  "color-bg-layout", "color-bg-container", "color-fill-2", "color-fill-selected", "color-border", "color-border-strong", "color-neutral-icon",
];
const SW_TEXT: TokenName[] = ["color-text", "color-text-secondary", "color-text-tertiary", "color-text-disabled"];
const SW_INK: TokenName[] = ["color-primary", "color-primary-hover", "color-accent", "color-brand"];

function Swatch({ name }: { name: TokenName }) {
  return (
    <div className={s.sw}>
      <i style={{ background: cssVar(name) }} />
      <span>
        {T.swatches[name] ?? name}
        <b>{tokens[name]}</b>
      </span>
    </div>
  );
}


function makeGroups(mode: HexMode): HexGroup[] {
  const states: Record<HexMode, string[]> = {
    node: ["ok", "ok", "ok", "ok", "ok", "warn", "ok", "err", "ok", "idle"],
    run: ["ok", "ok", "run", "ok", "err", "wait", "wait", "skip", "ok", "run"],
    check: ["ok", "ok", "warn", "ok", "err", "ok", "idle", "ok", "ok", "ok"],
    version: ["v1", "v1", "v2", "v1", "v3", "v1", "idle", "v2", "v1", "v1"],
  };
  return [{ key: "g", name: T.hexGroup, items: Array.from({ length: 26 }, (_, i) => ({ id: `${mode}-${i}`, state: states[mode][i % 10]!, name: `hd-prod-trade-${String(i + 1).padStart(2, "0")}`, ip: `10.32.4.${10 + i}` })) }];
}

type DemoHost = (typeof T.tableRows)[number];

/** 数据表格示例：工具栏、行高、列设置（“系统”默认隐藏）、行内操作、勾选后的批量操作条。 */
function TableDemo() {
  const { message } = App.useApp();
  const [q, setQ] = useState("");
  const [selected, setSelected] = useState<Key[]>([]);
  const [loadedAt, setLoadedAt] = useState(() => Date.now());
  const C = T.tableCols;
  const rows = useMemo(() => T.tableRows.filter((r) => r.name.includes(q.trim())), [q]);
  const columns: Column<DemoHost>[] = [
    { key: "name", title: C.name, width: 200, render: (_, r) => <NameLink onClick={() => message.info(r.name)}>{r.name}</NameLink> },
    { key: "ip", title: C.ip, width: 140, render: (_, r) => <span className="hi-num">{r.ip}</span> },
    { key: "status", title: C.status, width: 120, render: (_, r) => <StatusDot tone={r.tone}>{r.status}</StatusDot> },
    { key: "owner", title: C.owner, width: 120, dataIndex: "owner" },
    { key: "os", title: C.os, width: 160, dataIndex: "os", defaultHidden: true },
    {
      key: "ops", title: C.ops, width: 200, render: (_, r) => (
        <RowActions
          max={2}
          actions={[
            { key: "view", label: T.tableView, onClick: () => message.info(r.name) },
            { key: "exec", label: T.tableExec, onClick: () => message.info(r.name), disabled: r.tone === "error", disabledReason: T.tableOffline },
            { key: "remove", label: T.tableRemove, danger: true, onClick: () => message.info(r.name) },
          ]}
        />
      ),
    },
  ];
  const run = (label: string) => () => {
    void message.success(T.tableDone(selected.length, label));
    setSelected([]);
  };
  return (
    <DataTable<DemoHost>
      id="showcase.hosts"
      variant="inset"
      columns={columns}
      rowKey={(r) => r.id}
      data={rows}
      query={LOADED}
      total={rows.length}
      toolbar={{
        search: { value: q, onChange: setQ, placeholder: T.tableSearch },
        updatedAt: loadedAt,
        onRefresh: () => { setLoadedAt(Date.now()); void message.info(T.actionDemo(msg.common.refresh)); },
        actions: <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => void message.info(T.actionDemo(T.tableAdd))}>{T.tableAdd}</Button>,
      }}
      selection={{
        selected,
        onChange: setSelected,
        unit: T.tableUnit,
        actions: [
          { key: "exec", label: T.tableExec, onClick: run(T.tableExec) },
          { key: "remove", label: T.tableRemove, danger: true, onClick: run(T.tableRemove) },
        ],
      }}
      expandable={rowExpansion<DemoHost>({
        show: T.tableExpandShow,
        hide: T.tableExpandHide,
        name: (r) => r.name,
        render: (r) => <DescriptionList columns={3} items={[{ label: C.ip, value: r.ip }, { label: C.os, value: r.os }, { label: C.owner, value: r.owner }]} />,
      })}
      empty={{ title: T.emptyTitle }}
      noMatch={q ? { title: T.noMatch, onClear: () => setQ("") } : false}
      ariaLabel={T.table}
    />
  );
}

// U-13：组件总览只给平台管理员看，开发环境（vite dev）不限制
export function Component() {
  const me = useMe();
  if (!import.meta.env.DEV) {
    if (me.isLoading) return <PageLoading />;
    if (me.data?.user.isAdmin !== true) return <ForbiddenState />;
  }
  return <ShowcaseBody />;
}

function ShowcaseBody() {
  usePageCrumbs([]);
  const { message } = App.useApp();
  const [searchParams] = useSearchParams();
  const demo = (label: string) => { void message.info(T.actionDemo(label)); };
  const phoneSection = searchParams.get("section") ?? "overview";
  const phoneSectionTitle = T.phoneSections.find(([key]) => key === phoneSection)?.[1] ?? T.phoneSections[0]![1];
  const [scene, setScene] = useState("deploy");
  const [chips, setChips] = useState<string[]>(["order-service", "payment-gateway"]);
  const [code, setCode] = useState(T.sqlSample);
  const [hidden, setHidden] = useState<Record<string, string[]>>({});
  const [tab, setTab] = useState("basic");
  const [steps, setSteps] = useState(["confirm-m2", "deploy-orders"]);
  const [sideKey, setSideKey] = useState("core");
  const [sideSearch, setSideSearch] = useState("");
  const [timeRange, setTimeRange] = useState<{ range?: string; from?: string; to?: string }>({});
  const [remoteA, setRemoteA] = useState<string | undefined>("order-service");
  const [remoteB, setRemoteB] = useState<string | undefined>(T.scenes[0]);
  const [hexSelected, setHexSelected] = useState<Set<string>>(() => new Set(["node-0"]));
  const ansiLines = useMemo(() => toLogLines(T.logAnsiSample), []);
  const logLines = useMemo(() => toLogLines(T.logSample, (l) => l.startsWith("==>")), []);
  const modes: HexMode[] = ["node", "run", "check", "version"];

  return (
    <div className={s.page}>
      <div className={s.sheet}>
        <Panel
          height="auto"
          className={s.sec}
          title={T.colors}
        >
          <h3 className={s.h3}>{T.neutral}</h3>
          <div className={s.line}>{SW.map((n) => <Swatch key={n} name={n} />)}</div>
          <h3 className={s.h3}>{T.text}</h3>
          <div className={s.line}>{SW_TEXT.map((n) => <Swatch key={n} name={n} />)}</div>
          <h3 className={s.h3}>{T.inkAccent}</h3>
          <div className={s.line}>{SW_INK.map((n) => <Swatch key={n} name={n} />)}</div>
          <h3 className={s.h3}>{T.statusLine}</h3>
          <div className={s.line}>
            <StatusTag tone="success">{T.statusSamples.success}</StatusTag>
            <StatusTag tone="warning">{T.statusSamples.warning}</StatusTag>
            <StatusTag tone="error">{T.statusSamples.error}</StatusTag>
            <StatusTag tone="processing">{T.statusSamples.processing}</StatusTag>
            <StatusDot tone="success">{T.statusSamples.success}</StatusDot>
            <StatusDot tone="warning">{T.statusSamples.warning}</StatusDot>
            <StatusDot tone="error">{T.statusSamples.error}</StatusDot>
            <StatusDot tone="processing">{T.statusSamples.processing}</StatusDot>
            <StatusDot tone="neutral">{T.statusSamples.neutral}</StatusDot>
          </div>
          <h3 className={s.h3}>{T.envTypes}</h3>
          <div className={s.line}>
            <EnvClassTag cls="production" />
            <EnvClassTag cls="staging" />
            <EnvClassTag cls="development" />
            <EnvClassTag cls="custom" />
          </div>
          <LogoShowcase />
        </Panel>

        <Panel
          height="auto"
          className={s.sec}
          title={T.typography}
        >
          {T.typeRows.map(([spec, sample], i) => (
            <div key={spec} className={s.typeRow}>
              <span className={s.spec}>{spec}</span>
              <span className={[s.t28, s.t20, s.t16, s.t14, s.t13, s.t12][i]}>{sample}</span>
            </div>
          ))}
          <div className={s.typeRow}>
            <span className={s.spec}>13 / 20 · JetBrains Mono</span>
            <span className="hi-mono">{T.codeSample}</span>
          </div>
          <div className={s.typeRow}>
            <span className={s.spec}>{T.fontSampleSpec}</span>
            <span className={s.fontSample}>
              <span>{T.fontSampleText}</span>
              <span className="hi-strong">{T.fontSampleText}</span>
            </span>
          </div>
          <h3 className={s.h3}>{T.spacing}</h3>
          <div className={s.sp}>
            {[2, 4, 8, 12, 16, 20, 24, 32, 48].map((n) => (
              <div key={n}>
                <i style={{ width: n, height: n }} />
                {n}
              </div>
            ))}
          </div>
          <h3 className={s.h3}>{T.radius}</h3>
          <div className={s.rad}>
            {(["radius-xs", "radius-sm", "radius", "radius-lg", "radius-xl"] as TokenName[]).map((n) => (
              <div key={n}>
                <i style={{ borderRadius: cssVar(n) }} />
                {tokens[n]}
              </div>
            ))}
          </div>
        </Panel>

        <Panel
          height="auto"
          className={s.sec}
          title={T.buttons}
        >
          <h3 className={s.h3}>{T.btnTypes}</h3>
          <div className={s.line}>
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => demo(T.newProject)}>{T.newProject}</Button>
            <Button icon={<Upload size={16} aria-hidden />} onClick={() => demo(T.importProject)}>{T.importProject}</Button>
            <Button type="text" onClick={() => demo(T.exportLog)}>{T.exportLog}</Button>
            <Button type="link" onClick={() => demo(T.reset)}>{T.reset}</Button>
            <Button type="primary" danger onClick={() => demo(T.deleteEnv)}>{T.deleteEnv}</Button>
            <Button danger onClick={() => demo(T.terminate)}>{T.terminate}</Button>
            <IconButton label={msg.common.refresh} icon={<RefreshCw size={16} aria-hidden />} onClick={() => demo(msg.common.refresh)} />
            <IconButton label={msg.common.columnSettings} icon={<Columns3Cog size={16} aria-hidden />} onClick={() => demo(msg.common.columnSettings)} />
          </div>
          <h3 className={s.h3}>{T.btnStates}</h3>
          <div className={s.line}>
            <Button type="primary" onClick={() => demo(T.createProject)}>{T.createProject}</Button>
            <Button type="primary" loading>{T.saving}</Button>
            <Button type="primary" disabled>{T.createProject}</Button>
            <Button disabled>{T.importProject}</Button>
          </div>
          <h3 className={s.h3}>{T.btnSizes}</h3>
          <div className={s.line}>
            <Button type="primary" size="large" onClick={() => demo(T.createProject)}>{T.createProject}</Button>
            <Button type="primary" onClick={() => demo(T.createProject)}>{T.createProject}</Button>
            <Button size="small" onClick={() => demo(T.view)}>{T.view}</Button>
            <Button type="link" size="small" onClick={() => demo(T.view)}>{T.view}</Button>
            <Button type="link" size="small" onClick={() => demo(msg.common.export)}>{msg.common.export}</Button>
            <Button type="link" size="small" danger onClick={() => demo(msg.common.delete)}>{msg.common.delete}</Button>
          </div>
          <h3 className={s.h3}>{T.btnOrder}</h3>
          <div className={s.btnRight}>
            <Button onClick={() => demo(msg.common.cancel)}>{msg.common.cancel}</Button>
            <Button type="primary" onClick={() => demo(msg.common.save)}>{msg.common.save}</Button>
          </div>
          <div className={s.btnRight}>
            <Button danger onClick={() => demo(T.terminate)}>{T.terminate}</Button>
            <Button onClick={() => demo(T.testConnection)}>{T.testConnection}</Button>
            <Button type="primary" onClick={() => demo(msg.common.save)}>{msg.common.save}</Button>
          </div>
          <h3 className={s.h3}>{T.btnSection}</h3>
          <SectionTitle extra={<>
            <Button icon={<RefreshCw size={14} aria-hidden />} onClick={() => demo(msg.common.refresh)}>{msg.common.refresh}</Button>
            <Button type="primary" onClick={() => demo(T.createProject)}>{T.createProject}</Button>
          </>}>{T.sectionSample}</SectionTitle>
        </Panel>

        <Panel
          height="auto"
          className={s.sec}
          title={T.choices}
        >
          <div className={s.line}>
            <Checkbox defaultChecked>{T.checkbox}</Checkbox>
            <Checkbox indeterminate>{msg.common.selectAll}</Checkbox>
            <Checkbox disabled>{T.disabledCheckbox}</Checkbox>
            <Radio.Group defaultValue="a" options={[{ value: "a", label: T.radioA }, { value: "b", label: T.radioB }]} />
            <label className={s.inline}><Switch defaultChecked />{T.switchLabel}</label>
            <label className={s.inline}><Switch disabled />{T.disabledSwitch}</label>
            <Segmented options={[{ value: "table", label: T.segTable }, { value: "hex", label: T.segHex }]} />
            <Segmented options={[{ value: "table", icon: <Rows3 size={16} aria-label={T.segTable} /> }, { value: "hex", icon: <Hexagon size={16} aria-label={T.segHex} /> }]} />
          </div>
          <div className={s.block}>
            <OptionCards columns={2} label={T.scene} value={scene} onChange={setScene}
              options={[
                ...T.optionCards.map(([t, d], i) => ({ value: ["deploy", "upgrade", "scale"][i]!, title: t, description: d })),
                { value: "maint", title: T.disabledOptionTitle, description: T.disabledOptionDesc, disabled: true },
              ]} />
          </div>
          <div className={s.block}>
            <CheckList label={T.scene} value={chips} onChange={setChips} groups={T.chipGroups}
              options={[
                ...T.chips.map((c, i) => ({ value: c, label: c, group: T.chipGroups[i < 3 ? 0 : 1] })),
                { value: T.disabledChip, label: T.disabledChip, group: T.chipGroups[1], disabled: true },
              ]} />
          </div>
        </Panel>

        <Panel
          height="auto"
          className={[s.sec, s.wide].join(" ")}
          title={T.table}
        >
          <Typography.Paragraph type="secondary">{T.tableNote}</Typography.Paragraph>
          <TableDemo />
          <div className={s.block}>
            <DataTable<DemoHost>
              noFoot
              columns={[
                { key: "name", title: T.tableCols.name, width: 200, dataIndex: "name" },
                { key: "ip", title: T.tableCols.ip, width: 140, render: (_, r) => <span className="hi-num">{r.ip}</span> },
                { key: "status", title: T.tableCols.status, width: 120, render: (_, r) => <StatusDot tone={r.tone}>{r.status}</StatusDot> },
              ]}
              rowKey={(r) => r.id}
              data={T.tableRows.slice(0, 2)}
              query={LOADED}
              empty={{ title: T.emptyTitle }}
              panel={{ height: "auto", title: T.tableAutoTitle, subtitle: T.tableAutoNote, "aria-label": T.tableAutoTitle }}
            />
          </div>
          <div className={s.block}>
            <h3 className={s.h3}>{T.tableInsetEmptyTitle}</h3>
            <DataTable<DemoHost>
              variant="inset"
              noFoot
              columns={[
                { key: "name", title: T.tableCols.name, width: 200, dataIndex: "name" },
                { key: "ip", title: T.tableCols.ip, width: 140, render: (_, r) => <span className="hi-num">{r.ip}</span> },
                { key: "status", title: T.tableCols.status, width: 120, render: (_, r) => <StatusDot tone={r.tone}>{r.status}</StatusDot> },
              ]}
              rowKey={(r) => r.id}
              data={[]}
              query={LOADED}
              empty={{ title: T.emptyTitle }}
              ariaLabel={T.tableInsetEmptyTitle}
            />
          </div>
        </Panel>

        <Panel
          height="auto"
          className={s.sec}
          title={T.inputs}
        >
          <Flex vertical gap={24} className={s.form}>
            <Row gutter={[24, 16]}>
              <Col xs={24} lg={12}><Field label={T.name} required><Input placeholder={T.namePlaceholder} /></Field></Col>
              <Col xs={24} lg={12}><Field label={T.timeout}><InputNumber defaultValue={1500} controls={false} suffix={T.seconds} /></Field></Col>
              <Col xs={24} lg={12}><Field label={T.envId} help={T.readOnlyHint}><Input value="hd-prod" readOnly variant="filled" /></Field></Col>
              <Col xs={24} lg={12}><Field label={T.name} required error={T.error}><Input status="error" /></Field></Col>
              <Col xs={24} lg={12}><Field label={T.largeInputLabel}><Input size="large" placeholder={T.largeInputPlaceholder} /></Field></Col>
              <Col xs={24} lg={12}><Field label={T.disabledLabel}><Input value={T.disabledValue} disabled /></Field></Col>
            </Row>
            {steps.map((key, i) => (
              <FormGroup
                key={key}
                title={T.stepTitle(i + 1, key)}
                extra={steps.length > 1 && (
                  <IconButton danger label={T.removeStep(i + 1, key)} icon={<Trash2 size={16} aria-hidden />}
                    onClick={() => setSteps((prev) => prev.filter((k) => k !== key))} />
                )}
              >
                <Row gutter={[24, 16]}>
                  <Col xs={24} lg={12}><Field label={T.stepKey} required><Input defaultValue={key} /></Field></Col>
                  <Col xs={24} lg={12}><Field label={T.stepKind} required>
                    <Select defaultValue={T.stepKinds[i % 2]} options={T.stepKinds.map((v) => ({ value: v, label: v }))} />
                  </Field></Col>
                </Row>
              </FormGroup>
            ))}
            <Button type="dashed" block icon={<Plus size={16} aria-hidden />}
              onClick={() => setSteps((prev) => [...prev, "step-" + (prev.length + 1)])}>{T.addStep}</Button>
          </Flex>
        </Panel>

        <Panel
          height="auto"
          className={s.sec}
          title={T.selectUploadTitle}
        >
          <h3 className={s.h3}>{T.select}</h3>
          <div className={s.line}>
            <Select aria-label={T.selectSingle} style={{ width: 160 }} placeholder={T.scene} options={T.scenes.map((v) => ({ value: v, label: v }))} />
            <Select aria-label={T.selectFilter} style={{ width: 160 }} defaultValue={T.scenes[0]} options={T.scenes.map((v) => ({ value: v, label: v }))}
              labelRender={(it) => msg.common.filterValue(T.scene, it.label)} />
            <Select aria-label={T.selectMultiple} mode="multiple" style={{ width: 280 }} defaultValue={T.scenes.slice(0, 2)} options={T.scenes.map((v) => ({ value: v, label: v }))} maxTagCount={3} />
            <Select aria-label={T.selectDisabled} disabled style={{ width: 160 }} defaultValue={T.scenes[0]} options={T.scenes.map((v) => ({ value: v, label: v }))} />
            <TimeRangeFilter allowAll range={timeRange.range} from={timeRange.from} to={timeRange.to} onChange={setTimeRange} />
            <Button icon={<MoreHorizontal size={16} aria-hidden />} onClick={() => demo(msg.common.more)}>{msg.common.more}</Button>
          </div>
          <div className={[s.grid2, s.block].join(" ")}>
            <RemoteSelect
              aria-label={T.chips[0]}
              queryKey={["showcase", "remote-a"]}
              initialPage={{ items: T.chips.map((id) => ({ id, name: id })) }}
              fetchPage={async (q) => ({ items: T.chips.filter((id) => !q || id.includes(q)).map((id) => ({ id, name: id })) })}
              value={remoteA}
              onChange={(v) => setRemoteA(v)}
            />
            <RemoteSelect
              aria-label={T.scene}
              queryKey={["showcase", "remote-b"]}
              initialPage={{ items: T.scenes.map((id) => ({ id, name: id })) }}
              fetchPage={async (q) => ({ items: T.scenes.filter((id) => !q || id.includes(q)).map((id) => ({ id, name: id })) })}
              value={remoteB}
              onChange={(v) => setRemoteB(v)}
            />
          </div>
          <FileAndPickDemo />
        </Panel>

        <Panel
          height="auto"
          className={[s.sec, s.wide].join(" ")}
          title={T.phone}
        >
          <Typography.Paragraph type="secondary">{T.phoneNote}</Typography.Paragraph>
          <SplitPanel
            height="auto"
            side={<>
              <div className={s.demoPane}>{T.phoneSide}</div>
              <SectionNav
                label={T.phoneSectionLabel}
                active={phoneSection}
                groups={[
                  { items: T.phoneSections.slice(0, 2).map(([key, label]) => ({ key, label, to: `/console/components?section=${key}` })) },
                  { title: T.phoneSectionLabel, items: T.phoneSections.slice(2).map(([key, label], i) => ({ key, label, to: `/console/components?section=${key}`, count: i === 1 ? 3 : undefined })) },
                ]}
              />
            </>}
          >
            <PaneSection>
              <SectionTitle extra={<Button onClick={() => demo(msg.common.refresh)}>{msg.common.refresh}</Button>}>
                {`${T.phoneMain}${msg.common.titleSep}${phoneSectionTitle}`}
              </SectionTitle>
              <Hint>{T.paneNote}</Hint>
            </PaneSection>
            <PaneFill>
              <CodeViewer value={T.paneFillSample} language="yaml" ariaLabel={T.paneFillLabel} fill />
            </PaneFill>
          </SplitPanel>
          <div className={s.block}>
            <SplitPanel height="auto" phoneSideLabel={T.phoneTreeLabel} side={<div className={s.demoPane}>{T.phoneSide}</div>}>
              <div className={s.demoPane}>{T.phoneCollapsedMain}</div>
            </SplitPanel>
          </div>
        </Panel>

        <Panel
          height="auto"
          className={[s.sec, s.wide].join(" ")}
          title={T.tabsSteps}
        >
          <SubTabs aria-label={T.tabsSteps} active={tab} onChange={setTab} items={T.tabs.map(([k, l, n]) => ({ key: k, label: l, count: n }))} />
          <Steps current={1} size="small" items={T.steps.map((t) => ({ title: t }))} />
          <div className={s.lineSplit}>
            <span className="hi-muted">{msg.common.total("128")}</span>
            <Pagination total={128} defaultCurrent={1} showSizeChanger />
          </div>
        </Panel>

        <Panel
          height="auto"
          className={[s.sec, s.wide].join(" ")}
          title={T.progress}
        >
          <StatRow>
            <StatTile label={T.statLabel} value="42" unit="/ 45" sub={T.statSub} onClick={() => demo(T.statLabel)} spark={<Sparkline values={[40, 41, 43, 42, 44, 43, 45, 42, 41, 42, 44, 43, 42, 42]} label={T.sparkLabel} />} />
            <StatTile label={T.failLabel} value="5" sub={<Trend bad>{T.failSub}</Trend>} onClick={() => demo(T.failLabel)} />
          </StatRow>
          <StatRow bare>
            <StatTile label={T.statLabel} value="42" unit="/ 45" sub={T.statSub} />
            <StatTile label={T.failLabel} value="5" sub={<Trend bad>{T.failSub}</Trend>} />
          </StatRow>
          <div className={s.grid2}>
            <div className={s.block}>
              <StageBar total={4} done={2} stage={T.stage} />
              <div className={s.gap8} />
              <StageBar total={4} done={1} failed />
              <div className={s.gap8} />
              <StageBar total={4} done={4} allOk />
            </div>
            <div className={s.block}>
              <SegmentBar parts={[
                { tone: "success", label: T.segParts.ok, count: 18 },
                { tone: "processing", label: T.segParts.run, count: 4 },
                { tone: "error", label: T.segParts.err, count: 2 },
                { tone: "neutral", label: T.segParts.wait, count: 6 },
              ]} />
            </div>
          </div>
          <div className={s.block}><DescriptionList columns={4} items={T.kv.map(([l, v], i) => ({ label: l, value: v, hint: i === 0 ? T.kvHint : undefined }))} /></div>
          <div className={s.block}><DescriptionList items={T.desc.map(([l, v]) => ({ label: l, value: v }))} /></div>
          <FormatsDemo />
        </Panel>

        <Panel
          height="auto"
          className={s.sec}
          title={T.feedback}
        >
          <div className={s.stack}>
            <Notice type="info">{T.noticeInfo}</Notice>
            <Notice type="success">{T.noticeSuccess}</Notice>
            <Notice type="warning" action={<Button type="link" size="small" onClick={() => demo(T.viewNodes)}>{T.viewNodes}</Button>}>{T.noticeWarning}</Notice>
            <Notice type="error">{T.noticeError}</Notice>
          </div>
          <FeedbackOverlays />
        </Panel>

        <Panel
          height="auto"
          padding="none"
          className={s.sec}
          title={T.emptyTitle}
        >
          <div className={s.grid2}>
            <EmptyState title={T.emptyTitle} description={T.emptyDesc} action={<Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => void message.info(T.newProject)}>{T.newProject}</Button>} />
            <NoMatchState title={T.noMatch} onClear={() => void message.info(T.actionCleared)} />
            <ErrorState error={new Error(msg.common.errors.serviceUnavailable(503))} onRetry={() => void message.info(T.actionRetried)} />
            <ForbiddenState />
          </div>
          <EmptyState compact title={T.compactEmptyTitle} description={T.compactEmptyDesc} action={<Button onClick={() => void message.info(T.newProject)}>{T.newProject}</Button>} />
        </Panel>

        <Panel
          height="auto"
          padding="none"
          className={[s.sec, s.wide].join(" ")}
          title={T.stepTree}
        >
          <div className={s.grid3}>
            <div className={s.treeBox}>
              <StepTree label={T.stepTree} active="t7" items={T.treeItems.map(([level, label, state], i) => ({ key: `t${i}`, level, label, state, meta: level === 1 && i === 5 ? "1 / 3" : undefined }))} />
            </div>
            <div className={s.sideBox}>
              <SideList
                label={T.sideList}
                search={{ value: sideSearch, onChange: setSideSearch, placeholder: T.sideListSearch }}
                groups={[{
                  label: T.sideListGroup,
                  items: T.sideListItems
                    .filter(([, label]) => !sideSearch.trim() || label.includes(sideSearch.trim()))
                    .map(([key, label, hint, count]) => ({
                      key,
                      label,
                      hint,
                      count,
                      menu: key === "all" ? undefined : [
                        { key: "rename", label: T.sideListRename, onClick: () => void message.info(label) },
                        { key: "delete", label: T.sideListDelete, danger: true, onClick: () => void message.info(label) },
                      ],
                    })),
                }]}
                selected={sideKey}
                onSelect={setSideKey}
                create={{ label: T.sideListAdd, onClick: () => void message.info(T.sideListAdd) }}
              />
            </div>
            <SideTreeDemo />
          </div>
        </Panel>

        <Panel
          height="auto"
          className={[s.sec, s.wide].join(" ")}
          title={T.codeLog}
        >
          <div className={s.grid2}>
            <div>
              <h3 className={s.h3}>{T.codeTitle}</h3>
              <CodeEditor value={code} onChange={setCode} language="sql" ariaLabel={T.codeTitle} minHeight={140} />
            </div>
            <div>
              <h3 className={s.h3}>{T.logTitle}</h3>
              <div className={s.logBox}>
                <LogViewer lines={logLines} ariaLabel={T.logTitle} bordered endNote={msg.common.logEmpty} />
              </div>
              <h3 className={s.h3}>{T.logAnsiTitle}</h3>
              <div className={s.logBox}>
                <LogViewer lines={ansiLines} ariaLabel={T.logAnsiTitle} bordered />
              </div>
            </div>
          </div>
        </Panel>

        <Panel
          height="auto"
          padding="none"
          className={[s.sec, s.wide].join(" ")}
          title={T.listTimeline}
        >
          <div className={s.grid2}>
            <List
              dataSource={T.listRows}
              renderItem={([t, m], i) => (
                <List.Item key={t} actions={[<Button key="handle" size="small" onClick={() => demo(t)}>{T.handle}</Button>]}>
                  <List.Item.Meta avatar={i === 0 ? <AlertCircle size={16} aria-hidden /> : <CircleCheck size={16} aria-hidden />} title={t} description={m} />
                </List.Item>
              )}
            />
            <PaneSection>
              <Timeline items={T.timeline.map(([w, at], i) => ({ key: w, content: <Flex vertical gap={4}><span>{w}</span><Hint>{at}</Hint></Flex>, color: i === 0 ? "blue" : i === 1 ? "green" : "gray" }))} />
            </PaneSection>
          </div>
        </Panel>

        <Panel
          height="auto"
          className={[s.sec, s.wide].join(" ")}
          title={T.honeycomb}
        >
          <div className={s.grid2}>
            {modes.map((m) => {
              const groups = makeGroups(m);
              const counts: Record<string, number> = {};
              for (const it of groups[0]!.items) counts[it.state] = (counts[it.state] ?? 0) + 1;
              return (
                <div key={m}>
                  <h3 className={s.h3}>{T.hexModes[m]}</h3>
                  <HexLegend mode={m} counts={counts} hidden={hidden[m] ?? []} labels={T.hexLabels[m]!}
                    onToggle={(st) => setHidden((h) => ({ ...h, [m]: (h[m] ?? []).includes(st) ? (h[m] ?? []).filter((x) => x !== st) : [...(h[m] ?? []), st] }))} />
                  <div className={s.hexBox}>
                    <HexGrid
                      mode={m}
                      groups={groups}
                      labels={T.hexLabels[m]!}
                      hidden={hidden[m] ?? []}
                      hint={msg.common.hexHint}
                      ariaLabel={T.hexModes[m]}
                      selected={m === "node" ? hexSelected : undefined}
                      onSelect={m === "node" ? (ids) => { setHexSelected(ids); void message.info(T.hexSelectedCount(ids.size)); } : undefined}
                      onOpen={(it) => void message.info(T.hexOpened(it.name))}
                    />
                  </div>
                </div>
              );
            })}
          </div>
          <HexTiersDemo />
          <HexRefreshDemo />
          <div className={[s.grid2, s.block].join(" ")}>
            <div>
              <h3 className={s.h3}>{T.chartPalette}</h3>
              <div className={s.palette}>
                {(["chart-1", "chart-2", "chart-3", "chart-4", "chart-5", "chart-6", "chart-7", "chart-8"] as TokenName[]).map((n, i) => (
                  <div key={n}>
                    <i style={{ background: cssVar(n) }} />
                    {i + 1}
                    <b>{tokens[n]}</b>
                  </div>
                ))}
              </div>
              <div className={s.line} style={{ marginTop: 16 }}>
                <Tag>{T.scenes[0]}</Tag>
                <Tag>{T.scenes[1]}</Tag>
                <Button icon={<Download size={16} aria-hidden />} onClick={() => demo(msg.common.export)}>{msg.common.export}</Button>
              </div>
            </div>
            <ChartShowcase />
          </div>
        </Panel>
      </div>
    </div>
  );
}
