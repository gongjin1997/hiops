// 组件总览页的交互子示例（DESIGN.md 10.3、P6-02）：产品标志多尺寸多背景、弹层与确认、文件上传与点选、4.7 数据格式、目录树与蜂窝分档聚合。
import { useId, useMemo, useRef, useState } from "react";
import { App, Button, Flex, Form, Input, Popconfirm, Segmented, Select, Switch, Tooltip } from "antd";
import { msg } from "@/i18n";
import { Logo } from "@/components/Logo/Logo";
import { FileUpload } from "@/components/FileUpload/FileUpload";
import { HexGrid, type HexGroup, type HexItem } from "@/components/Hex/HexGrid";
import { TimeSeries, type Series } from "@/components/Chart/TimeSeries";
import { Bytes, CopyText, DescriptionList, Duration, Field, FileField, FormDrawer, FormModal, ObjectSummary, OneTimeSecret, PathText, Person, PickList, ReasonModal, SideTree, StatusTag, Time, useConfirm, useErrorFocus, type TreeItem } from "@/foundation";
import s from "./showcase.module.css";

const T = msg.showcase;
const LOGO_SIZES = [16, 24, 32, 48] as const;

export function LogoShowcase() {
  const surfaces = [
    { key: "canvas", label: T.brandBgCanvas, cls: s.logoCanvas },
    { key: "card", label: T.brandBgCard, cls: s.logoWhite },
    { key: "dark", label: T.brandBgDark, cls: s.logoDark },
  ] as const;
  return (
    <>
      <h3 className={s.h3}>{T.brandLogo}</h3>
      <div className={s.logoGrid}>
        {surfaces.map((sf) => (
          <div key={sf.key} className={[s.logoCard, sf.cls].join(" ")} data-logo-surface={sf.key}>
            <span className={s.logoLabel}>{sf.label}</span>
            <div className={s.logoSizes}>
              {LOGO_SIZES.map((sz) => (
                <div key={sz} className={s.logoItem}>
                  <Logo size={sz} title={`${T.brandTitle} ${sz}px`} />
                  <span>{sz}</span>
                </div>
              ))}
            </div>
          </div>
        ))}
      </div>
    </>
  );
}

export function FeedbackOverlays() {
  const { message } = App.useApp();
  const confirm = useConfirm();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [reasonOpen, setReasonOpen] = useState(false);
  // 抽屉表单：名称空着点保存，演示滚到出错的字段并聚焦（5.4）
  const drawerFields = useRef<HTMLDivElement>(null);
  const [drawerName, setDrawerName] = useState("");
  const [drawerTried, setDrawerTried] = useState(false);
  const showDrawerErrors = useErrorFocus(drawerFields);
  const closeDrawer = () => { setDrawerOpen(false); setDrawerName(""); setDrawerTried(false); };
  const [popOpen, setPopOpen] = useState(false);
  const popCancelId = useId();
  const popTriggerRef = useRef<HTMLButtonElement>(null);

  const openPop = (next: boolean) => {
    setPopOpen(next);
    if (next) {
      window.requestAnimationFrame(() => {
        window.requestAnimationFrame(() => {
          document.getElementById(popCancelId)?.focus({ preventScroll: true });
        });
      });
    }
  };

  const runL2Confirm = async () => {
    const ok = await confirm({
      title: T.popTitle,
      content: T.popBody,
      okText: T.remove,
      danger: true,
    });
    void message.info(ok ? T.actionConfirmed : T.actionCancelled);
  };

  const runL3Confirm = async () => {
    const ok = await confirm({
      title: T.confirmL3Title,
      content: T.confirmL3Body,
      okText: T.confirmL3Ok,
      danger: true,
      productionLabel: T.confirmL3Prod,
      typeKind: "environment",
      typeToConfirm: T.confirmL3Env,
    });
    void message.info(ok ? T.actionConfirmed : T.actionCancelled);
  };

  return (
    <>
      <div className={s.line} style={{ marginTop: 16 }}>
        <Button onClick={() => void message.success(T.toast)}>{T.showToast}</Button>
        <Tooltip title={T.tooltip}><Button onClick={() => void message.info(T.actionDemo(T.tooltip))}>{T.tooltip}</Button></Tooltip>
        <Popconfirm
          open={popOpen}
          onOpenChange={openPop}
          title={T.popTitle}
          description={T.popBody}
          okText={T.remove}
          okButtonProps={{ danger: true }}
          cancelText={msg.common.cancel}
          cancelButtonProps={{
            id: popCancelId,
            onKeyDown: (e) => {
              if (e.key === "Escape") {
                e.preventDefault();
                setPopOpen(false);
                popTriggerRef.current?.focus({ preventScroll: true });
              }
            },
          }}
          onCancel={() => {
            setPopOpen(false);
            popTriggerRef.current?.focus({ preventScroll: true });
          }}
          onConfirm={() => {
            setPopOpen(false);
            void message.success(T.actionConfirmed);
          }}
        >
          <Button ref={popTriggerRef} danger>{T.remove}</Button>
        </Popconfirm>
        <Button onClick={() => setDialogOpen(true)}>{T.longDialog}</Button>
        <Button onClick={() => setDrawerOpen(true)}>{T.formDrawerBtn}</Button>
        <Button onClick={() => void runL2Confirm()}>{T.confirmL2Btn}</Button>
        <Button danger onClick={() => void runL3Confirm()}>{T.confirmL3Btn}</Button>
        <Button onClick={() => setReasonOpen(true)}>{T.reasonBtn}</Button>
      </div>

      <h3 className={s.h3}>{T.secretSection}</h3>
      <OneTimeSecret
        secret="demo-enroll-example-0001"
        warning={T.secretWarning}
        filename="demo-enroll-example.txt"
      />

      <FormModal open={dialogOpen} title={T.longDialogTitle} onClose={() => setDialogOpen(false)} onSubmit={() => setDialogOpen(false)}>
        <Form layout="vertical">
          <Form.Item label={T.dialogFields.key} required><Input defaultValue="order.datasource" /></Form.Item>
          <Form.Item label={T.dialogFields.label}>
            <Select defaultValue={T.dialogLabels[0]} options={T.dialogLabels.map((v) => ({ value: v, label: v }))} />
          </Form.Item>
          <Form.Item label={T.dialogFields.value} extra={T.longDialogNote}>
            <Input.TextArea rows={14} defaultValue={T.dialogValue} />
          </Form.Item>
          <Form.Item label={T.dialogFields.sensitive}><Switch /></Form.Item>
          <Form.Item label={T.dialogFields.description}><Input.TextArea rows={3} /></Form.Item>
        </Form>
      </FormModal>

      <FormDrawer open={drawerOpen} size={480} title={T.formDrawerTitle} onClose={closeDrawer} onSubmit={() => {
        setDrawerTried(true);
        showDrawerErrors();
        if (!drawerName.trim()) return;
        closeDrawer();
        void message.success(T.toast);
      }}>
        <Flex vertical gap={24} ref={drawerFields}>
          <Field label={T.envId} help={T.readOnlyHint}><Input value="hd-prod" readOnly variant="filled" /></Field>
          <Field label={T.name} required error={drawerTried && !drawerName.trim() ? msg.common.fieldRequired(T.name) : undefined}>
            <Input value={drawerName} onChange={(e) => setDrawerName(e.target.value)} />
          </Field>
        </Flex>
      </FormDrawer>

      <ReasonModal
        open={reasonOpen}
        danger
        title={T.reasonTitle}
        submitText={T.reasonSubmit}
        onClose={() => setReasonOpen(false)}
        onSubmit={(reason) => {
          setReasonOpen(false);
          void message.info(T.actionReasonDone(reason));
        }}
      />
    </>
  );
}

export function FileAndPickDemo() {
  const [pickedFile, setPickedFile] = useState<File | undefined>();
  const [pickedKey, setPickedKey] = useState<string>("pkg-1");

  return (
    <>
      <h3 className={s.h3}>{T.fileUploadSection}</h3>
      <Flex vertical gap={12}>
        <Field label={T.fileFieldLabel}>
          <FileField value={pickedFile} onChange={setPickedFile} accept=".yaml,.yml,.conf,.txt" />
        </Field>
        <FileUpload
          maxBytes={128 * 1024 * 1024}
          accept=".tar.gz,.tgz,.zip,.txt"
          validate={(file) => (file.size === 0 ? T.error : undefined)}
          upload={async (file, req) => {
            req.onProgress(file.size || 1, file.size || 1);
            if (req.signal.aborted) throw new Error("aborted");
            return { name: file.name };
          }}
        />
      </Flex>
      <h3 className={s.h3}>{T.pickListSection}</h3>
      <PickList
        label={T.pickListSection}
        selected={pickedKey}
        onPick={setPickedKey}
        items={T.pickListItems.map(([key, title, meta, disabled]) => ({
          key,
          title,
          meta: [meta],
          disabled,
        }))}
      />
    </>
  );
}

export function FormatsDemo() {
  const F = T.formatLabels;
  return (
    <div className={s.block}>
      <h3 className={s.h3}>{T.formatsSection}</h3>
      <ObjectSummary
        name={T.summaryName}
        meta={<StatusTag tone="success">{T.statusSamples.success}</StatusTag>}
        facts={[
          { label: F.person, value: <Person name={T.personName} username="ligong" /> },
          { label: F.time, value: <Time value="2026-12-02T06:32:08Z" /> },
        ]}
      />
      <div className={s.block}>
        <DescriptionList
          columns={4}
          items={[
            { label: F.relative, value: <Time value="2026-12-02T06:32:08Z" relative /> },
            { label: F.duration, value: <Duration seconds={157} /> },
            { label: F.bytes, value: <Bytes value={12_897_484} /> },
            { label: F.hash, value: <CopyText value="sha256:9f2c8b7d4e1a6c3f0b5d2e8a7c4f1b9e41b" /> },
            { label: F.path, value: <PathText value="/opt/hiops/releases/order-service/3.2.0.12/app.jar" /> },
            { label: F.empty, value: null },
          ]}
        />
      </div>
    </div>
  );
}

export function SideTreeDemo() {
  const { message } = App.useApp();
  const [selected, setSelected] = useState("trade");
  const root: TreeItem = useMemo(
    () => ({
      key: "all",
      label: T.sideTreeRoot,
      count: 18,
      children: T.sideTreeGroups.map(([key, label, child], idx) => ({
        key,
        label,
        count: idx === 0 ? 12 : 6,
        children: [{ key: `${key}-sub`, label: child, count: 6, children: [] }],
      })),
    }),
    [],
  );

  return (
    <div className={s.sideBox}>
      <SideTree
        label={T.sideTree}
        placeholder={T.sideTreeSearch}
        root={root}
        selected={selected}
        onSelect={setSelected}
        noMatch={T.sideTreeNoMatch}
        menu={(key) =>
          key === "all"
            ? []
            : [
                { key: "rename", label: T.sideListRename, onClick: () => void message.info(key) },
                { key: "delete", label: T.sideListDelete, danger: true, onClick: () => void message.info(key) },
              ]
        }
      />
    </div>
  );
}

function makeTierGroup(prefix: string, name: string, count: number): HexGroup[] {
  return [{
    key: prefix,
    name,
    items: Array.from({ length: count }, (_, i) => ({
      id: `${prefix}-${i}`,
      state: i === 5 || i === 41 ? "err" : i === 12 || i === 29 ? "warn" : i === count - 1 ? "idle" : "ok",
      name: `hd-prod-${prefix}-${String(i + 1).padStart(3, "0")}`,
      ip: `10.32.${Math.floor(i / 200) + 1}.${(i % 200) + 10}`,
    })),
  }];
}

export function HexTiersDemo() {
  const [showAgg, setShowAgg] = useState(false);
  const tier28 = useMemo(() => makeTierGroup("t28", T.hexTier28, 24), []);
  const tier16 = useMemo(() => makeTierGroup("t16", T.hexTier16, 48), []);
  const tier10 = useMemo(() => makeTierGroup("t10", T.hexTier10, 96), []);
  const aggGroups = useMemo<HexGroup[]>(() => {
    if (!showAgg) return [];
    const mods = 12;
    const per = 417;
    return Array.from({ length: mods }, (_, m) => {
      const count = m === mods - 1 ? 5001 - per * (mods - 1) : per;
      return {
        key: `mod-${m + 1}`,
        name: T.hexAggModule(m + 1),
        items: Array.from({ length: count }, (_, i) => ({
          id: `m${m + 1}-${i}`,
          state: i === 0 && m % 3 === 0 ? "err" : i === 1 && m % 2 === 0 ? "warn" : "ok",
          name: `hd-mod${m + 1}-${String(i + 1).padStart(3, "0")}`,
        })),
      };
    });
  }, [showAgg]);

  return (
    <>
      <h3 className={s.h3}>{T.hexTiers}</h3>
      <div className={s.grid3}>
        <HexGrid mode="node" size={28} groups={tier28} labels={T.hexLabels.node!} ariaLabel={T.hexTier28} />
        <HexGrid mode="node" size={16} groups={tier16} labels={T.hexLabels.node!} ariaLabel={T.hexTier16} />
        <HexGrid mode="node" size={10} groups={tier10} labels={T.hexLabels.node!} ariaLabel={T.hexTier10} />
      </div>
      <div className={s.block}>
        <Button onClick={() => setShowAgg((v) => !v)}>
          {showAgg ? T.hexAggToggleOff : T.hexAggToggleOn}
        </Button>
        {showAgg && (
          <div className={s.hexBox}>
            <HexGrid mode="node" groups={aggGroups} labels={T.hexLabels.node!} ariaLabel={T.hexAggLabel} />
          </div>
        )}
      </div>
    </>
  );
}

function makeRefreshItems(): HexItem[] {
  return [
    { id: "rf-1", state: "ok", name: "hd-live-01", ip: "10.32.8.11" },
    { id: "rf-2", state: "ok", name: "hd-live-02", ip: "10.32.8.12" },
    { id: "rf-3", state: "warn", name: "hd-live-03", ip: "10.32.8.13" },
    { id: "rf-4", state: "ok", name: "hd-live-04", ip: "10.32.8.14" },
    { id: "rf-5", state: "err", name: "hd-live-05", ip: "10.32.8.15" },
    { id: "rf-6", state: "ok", name: "hd-live-06", ip: "10.32.8.16" },
  ];
}

/** 原位刷新演示（DESIGN.md 5.19 行为 1）：验证删除留空、新增排到组尾、状态原位刷新、异常优先/显式重排与卸载清空。 */
export function HexRefreshDemo() {
  const [items, setItems] = useState<HexItem[]>(() => makeRefreshItems());
  const [badFirst, setBadFirst] = useState(false);
  const [layoutKey, setLayoutKey] = useState(0);
  const [mountKey, setMountKey] = useState(0);
  const [selected, setSelected] = useState<Set<string>>(() => new Set(["rf-2"]));
  const seqRef = useRef(7);

  const groups = useMemo<HexGroup[]>(() => [{ key: "rf", name: T.hexGroup, items }], [items]);

  const toggleSecond = () => {
    setItems((prev) => prev.map((it) => (it.id === "rf-2" ? { ...it, state: it.state === "ok" ? "err" : "ok" } : it)));
  };

  const deleteFirst = () => {
    setItems((prev) => (prev.length > 1 ? prev.slice(1) : prev));
  };

  const addHost = () => {
    const n = seqRef.current;
    seqRef.current += 1;
    const added: HexItem = {
      id: `rf-${n}`,
      state: "ok",
      name: `hd-live-00-${n}`,
      ip: `10.32.8.${10 + n}`,
    };
    // 故意把新项插在输入数组开头，验证原位刷新仍把新增排到组尾而不回填删空位
    setItems((prev) => [added, ...prev]);
  };

  const resetAll = () => {
    seqRef.current = 7;
    setItems(makeRefreshItems());
    setBadFirst(false);
    setSelected(new Set(["rf-2"]));
    setLayoutKey((k) => k + 1);
  };

  return (
    <div className={s.block}>
      <Flex align="center" justify="space-between" gap={8} wrap>
        <h3 className={s.h3}>{T.hexRefreshTitle}</h3>
        <Flex align="center" gap={8} wrap>
          <Button size="small" onClick={toggleSecond}>{T.hexRefreshToggleState}</Button>
          <Button size="small" onClick={deleteFirst} disabled={items.length <= 1}>{T.hexRefreshDeleteFirst}</Button>
          <Button size="small" onClick={addHost}>{T.hexRefreshAddTail}</Button>
          <label className={s.inline}>
            <Switch size="small" checked={badFirst} onChange={setBadFirst} aria-label={T.hexRefreshBadFirst} />
            {T.hexRefreshBadFirst}
          </label>
          <Button size="small" onClick={() => setLayoutKey((k) => k + 1)}>{T.hexRefreshRelayout}</Button>
          <Button size="small" onClick={() => setMountKey((k) => k + 1)}>{T.hexRefreshRemount}</Button>
          <Button size="small" onClick={resetAll}>{T.hexRefreshReset}</Button>
        </Flex>
      </Flex>
      <div className={s.hexBox}>
        <HexGrid
          key={mountKey}
          mode="node"
          size={28}
          groups={groups}
          labels={T.hexLabels.node!}
          badFirst={badFirst}
          layoutKey={layoutKey}
          selected={selected}
          onSelect={setSelected}
          ariaLabel={T.hexRefreshLabel}
        />
      </div>
    </div>
  );
}

/** 图表示例（18 号设计稿“三个环境近四周的部署次数”，DESIGN.md 5.19）：复用 TimeSeries 呈现三序列柱图、图例、等价数据表与无数据空态。 */
export function ChartShowcase() {
  const [view, setView] = useState<"chart" | "table">("chart");
  const [emptyMode, setEmptyMode] = useState(false);

  const series = useMemo<Series[]>(() => {
    const [prod, stg, dev] = T.chartEnvs;
    if (emptyMode) {
      return [
        { name: prod, data: [0, 0, 0, 0] },
        { name: stg, data: [0, 0, 0, 0] },
        { name: dev, data: [0, 0, 0, 0] },
      ];
    }
    return [
      { name: prod, data: [16, 22, 19, 32] },
      { name: stg, data: [10, 14, 17, 12] },
      { name: dev, data: [6, 8, 5, 10] },
    ];
  }, [emptyMode]);

  return (
    <div>
      <Flex align="center" justify="space-between" gap={8} wrap>
        <h3 className={s.h3}>{T.chartTitle}</h3>
        <Flex align="center" gap={8} wrap>
          <Segmented
            size="small"
            aria-label={T.chartTitle}
            value={view}
            onChange={(v) => setView(v as "chart" | "table")}
            options={[
              { value: "chart", label: T.chartViewChart },
              { value: "table", label: T.chartViewTable },
            ]}
          />
          <Button size="small" aria-pressed={emptyMode} onClick={() => setEmptyMode((v) => !v)}>
            {emptyMode ? T.chartEmptyRestore : T.chartEmptyToggle}
          </Button>
        </Flex>
      </Flex>
      <div className={s.block}>
        <TimeSeries
          kind="bar"
          x={T.chartWeeks}
          series={series}
          unit={T.chartUnit}
          ariaLabel={T.chartTitle}
          asTable={view === "table"}
          height={220}
        />
      </div>
    </div>
  );
}
