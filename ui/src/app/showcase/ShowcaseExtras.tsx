// 组件总览页的交互子示例（DESIGN.md 10.3、P6-02）：产品标志多尺寸多背景、弹层与确认、文件上传与点选、4.7 数据格式、目录树与蜂窝分档聚合。
import { useId, useMemo, useRef, useState } from "react";
import { App, Button, Flex, Form, Input, Popconfirm, Segmented, Select, Switch, Tooltip } from "antd";
import { msg } from "@/i18n";
import { Logo } from "@/components/Logo/Logo";
import { FileUpload } from "@/components/FileUpload/FileUpload";
import { HexGrid, type HexGroup } from "@/components/Hex/HexGrid";
import { TimeSeries, type Series } from "@/components/Chart/TimeSeries";
import { Bytes, CopyText, DescriptionList, Duration, Field, FileField, FormDrawer, FormModal, ObjectSummary, OneTimeSecret, PathText, Person, PickList, ReasonModal, SideTree, StatusTag, Time, useConfirm, type TreeItem } from "@/foundation";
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
        <Tooltip title={T.tooltip}><Button>{T.tooltip}</Button></Tooltip>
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

      <FormDrawer open={drawerOpen} size={480} title={T.formDrawerTitle} onClose={() => setDrawerOpen(false)} onSubmit={() => { setDrawerOpen(false); void message.success(T.toast); }}>
        <Form layout="vertical">
          <Form.Item label={T.name} required><Input defaultValue={T.confirmL3Env} /></Form.Item>
          <Form.Item label={T.envId} extra={T.readOnlyHint}><Input value="hd-prod" readOnly variant="filled" /></Form.Item>
        </Form>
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
