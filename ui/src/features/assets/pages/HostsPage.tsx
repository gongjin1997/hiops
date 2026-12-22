// 主机资产（docs/design/页面设计.md 7.6、5.36，P2）：左栏业务拓扑/资源分组树 + 右栏表格与蜂窝双视图、接入主机、重新归类、生命周期流转。
import { type Key, useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { useLocation, useNavigate, useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { App, Badge, Button, Dropdown, Flex, Form, Input, Popover, Segmented, Select, Skeleton, Space, Switch } from "antd";
import { ChevronDown, ListFilter, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { AssetSidebar, useAssetTree } from "../sections/AssetSidebar";
import { ALL } from "../assetTree";
import { HexGrid, HexLegend, hexSizeFor } from "@/components/Hex/HexGrid";
import { ChannelTags, splitHostList } from "@/components/HostPicker/HostPicker";
import { usePermissions } from "@/lib/auth";
import { envHref, envKeys, normalizeEnvClass, productionConfirmMeta, selectSessionEnvironment, sortEnvironments, switchEnvPath,
  useCurrentEnvironment, useEnvironments, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { HostActionModal, useHostWrite, useHostWriteAccess, type HostAction } from "../hostForms";
import M from "../hostMessages.json";
import E from "../hostEmpty.json";
import T from "../treeMessages.json";
import fieldStyle from "../hostForms.module.css";
import { enc } from "@/lib/request/client";
import {
  assetKeys,
  createHost,
  deleteHosts,
  masterLevel,
  setHostLifecycle,
  type Host,
  type HostInput,
} from "../api";
import { labelOf, statusOf, statusOptions } from "@/lib/status";
import { EnrollDrawer } from "../sections/EnrollDrawer";
import { ReclassifyModal } from "../sections/ReclassifyModal";
import { downloadCsv, isValidIpAddress } from "../util";
import s from "../assets.module.css";

import { abnormal, labels, summarize, useHealth } from "@/lib/overview/health";
import L from "@/lib/overview/summary.json";
import { type Column, ConfirmProvider, DataTable, EmptyState, ErrorState, FilterSelect, ForbiddenState, FormDrawer, Hint, IconButton, Mono, NameLink, NoMatchState, PaneSection, RowActions, SplitPanel, Status, Toolbar, type ToolbarProps, useConfirm } from "@/foundation";

const A = msg.assets;
const H = A.hosts;

const FOCUSABLE_SELECTOR = 'button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])';

function getFocusable(root: ParentNode, exclude?: HTMLElement | null): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter((el) => {
    if (exclude?.contains(el)) return false;
    if (el.getAttribute("aria-hidden") === "true" || el.tabIndex < 0) return false;
    if (el.closest("[hidden], [aria-hidden='true']")) return false;
    const style = window.getComputedStyle(el);
    if (style.display === "none" || style.visibility === "hidden") return false;
    return true;
  });
}

export function HostsPage() {
  const env = useRequiredEnvId();
  return <EnvironmentHosts key={env} env={env} />;
}

function EmptyEnvironment({ env, onRetry, onEnroll }: { env: string; onRetry: () => void; onEnroll?: () => void }) {
  const trigger = useRef<HTMLButtonElement>(null);
  const environments = useEnvironments();
  const client = useQueryClient();
  const location = useLocation();
  const navigate = useNavigate();
  const { message } = App.useApp();
  // 列表查询兼容旧数组，缺少明细或总数不符时不能推断当前环境为空。
  const raw = client.getQueryData<{ items?: unknown; total?: number }>(assetKeys.hosts(env));
  if (!Array.isArray(raw) && (!Array.isArray(raw?.items) || (raw.total !== undefined && raw.total !== 0))) {
    return <ErrorState error={new Error(E.incomplete)} onRetry={onRetry} />;
  }
  const choices = environments.isSuccess ? environments.data : [];
  const current = choices.find((e) => e.id === env);
  const others = current ? sortEnvironments(choices.filter((e) => e.id !== env)) : [];
  const description = current?.name ? E.current.replace("{name}", () => current.name) : E.unnamed;
  const select = (id: string) => {
    if (!others.some((e) => e.id === id)) return;
    void selectSessionEnvironment(id).catch(() => void message.warning(msg.shell.envPanel.rememberFailed));
    void client.invalidateQueries({ queryKey: envKeys.list });
    void navigate(switchEnvPath(location.pathname, location.search, id, "assets/hosts"));
  };
  // 能接入主机的人，下一步就是接入（D77）；换环境走顶栏。
  if (onEnroll) return <EmptyState title={H.emptyTitle} description={description + E.enroll} action={<Button type="primary" onClick={onEnroll}>{H.enroll}</Button>} />;
  return <EmptyState title={H.emptyTitle}
    description={description + (others.length ? E.switch : current ? msg.shell.envPanel.onlyOne : "")}
    action={others.length > 0 && <Dropdown trigger={["click"]} autoFocus classNames={{ root: "hi-env-popup" }}
      menu={{
        items: others.map((e) => ({ key: e.id, label: e.name })),
        onClick: ({ key }) => select(key),
        onKeyDown: (event) => { if (event.key === "Escape") trigger.current?.focus({ preventScroll: true }); },
      }}>
      <Button ref={trigger} size="small" aria-haspopup="menu">{msg.shell.envPanel.title}<ChevronDown size={14} aria-hidden /></Button>
    </Dropdown>} />;
}

function EnvironmentHosts({ env }: { env: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const navigate = useNavigate();
  const client = useQueryClient();
  const { message } = App.useApp();
  const confirm = useConfirm();
  const perms = usePermissions(env);
  const list = useListState({ filterKeys: ["channel", "lifecycle", "region", "health"] });

  const canWrite = useHostWriteAccess(env);
  const canEnroll = perms.has("node.agent:write");
  const isProd = normalizeEnvClass(envObj?.class) === "production";

  const state = useAssetTree(env);
  const { hosts, topology, master: masterData, filtered: scoped } = state;
  const [params, setParams] = useSearchParams();
  const view = params.get("view") === "hex" ? "hex" : "table";
  const setView = (value: string) => {
    const next = new URLSearchParams(params);
    if (value === "hex") next.set("view", value);
    else next.delete("view");
    setParams(next, { replace: true });
  };
  const bad = list.filters.health === "abnormal";
  const showHealth = view === "hex" || bad;
  const health = useHealth(env, hosts.error ? undefined : hosts.data, showHealth);
  const { classify } = health;
  const [groupBy, setGroupBy] = useState<"module" | "region" | "zone" | "channel">("module");
  const [onlyBad, setOnlyBad] = useState(false);
  const [badFirst, setBadFirst] = useState(true);
  const [hiddenStates, setHiddenStates] = useState<string[]>([]);

  const [filterOpen, setFilterOpen] = useState(false);
  const filterPanelId = useId();
  const filterTriggerRef = useRef<HTMLButtonElement>(null);
  const filterPanelRef = useRef<HTMLDivElement>(null);
  const selectOpenOnEscRef = useRef(false);
  const focusFirstFilter = useCallback(() => {
    const panel = filterPanelRef.current;
    if (!panel) return false;
    if (panel.contains(document.activeElement)) return true;
    const first = getFocusable(panel)[0];
    if (first) {
      first.focus({ preventScroll: true });
      return document.activeElement === first;
    }
    panel.focus({ preventScroll: true });
    return document.activeElement === panel;
  }, []);
  useEffect(() => {
    if (!filterOpen) return;
    if (focusFirstFilter()) return;
    const frame = window.requestAnimationFrame(() => {
      focusFirstFilter();
    });
    return () => window.cancelAnimationFrame(frame);
  }, [filterOpen, focusFirstFilter]);
  const [addOpen, setAddOpen] = useState(false);
  const [enrollOpen, setEnrollOpen] = useState(false);
  const [reclassifyOpen, setReclassifyOpen] = useState(false);
  const [edit, setEdit] = useState<{ host: Host; action: HostAction }>();
  const [selected, setSelected] = useState<Key[]>([]);
  useEffect(() => {
    if (!canWrite) { setAddOpen(false); setEdit(undefined); setSelected([]); }
  }, [canWrite]);
  const latest = edit && hosts.data?.find(h => h.id === edit.host.id);
  const restoring = edit?.host.lifecycleStatus === "retired"
    && edit.action.kind === "lifecycle" && edit.action.to === "active";
  const stale = !!edit && (!latest || !!hosts.error
    || latest.hostName !== edit.host.hostName || latest.address !== edit.host.address
    || latest.revision !== edit.host.revision || latest.lifecycleStatus !== edit.host.lifecycleStatus
    || (latest.lifecycleStatus === "retired" && !restoring)
    || (edit.action.kind !== "lifecycle" && !!latest.activeRequest));

  const regions = useMemo(
    () => (state.canRead ? masterData.data ?? [] : []).filter((m) => masterLevel(m.sourceType) === "region"),
    [masterData.data, state.canRead],
  );
  const zones = useMemo(
    () => (state.canRead ? masterData.data ?? [] : []).filter((m) => masterLevel(m.sourceType) === "zone"),
    [masterData.data, state.canRead],
  );

  const filtered = useMemo(() => {
    const terms = splitHostList(list.q.toLowerCase());
    const ch = list.filters.channel;
    const lc = list.filters.lifecycle;
    const reg = list.filters.region;
    return scoped.filter((h) => {
      if (bad && !abnormal(classify(h).state)) return false;
      if (ch && h.channelType !== ch) return false;
      if (lc && h.lifecycleStatus !== lc) return false;
      if (reg && h.regionId !== reg && h.regionName !== reg) return false;
      if (!terms.length) return true;
      return terms.some((t) => h.hostName.toLowerCase().includes(t) || h.address.includes(t));
    });
  }, [scoped, list.q, list.filters, bad, classify]);

  // 批量操作只作用于看得见的勾选行：筛选藏起来的不算，筛选放开后仍是勾选的
  const picked = useMemo(() => filtered.filter((h) => selected.includes(h.id)), [filtered, selected]);
  // P6-09：删除只打标记（决策 D59）。一台、非生产是 L2；多台或生产环境是 L3（DESIGN 8.3），
  // 多台输入环境名称，生产环境的一台输入主机名，和退役一致。失败原因留在确认框里。
  const askDelete = () => {
    const rows = picked;
    if (!rows.length) return;
    const ids = rows.map((h) => h.id);
    const prod = productionConfirmMeta(envObj, env);
    void confirm({
      title: H.deleteTitle(rows.length, rows[0].hostName),
      content: <>
        <p>{H.deleteBody}</p>
        <p>{H.deleteRule}</p>
        {rows.length > 1 && <p>{H.deleteNames(rows.map((h) => h.hostName))}</p>}
      </>,
      okText: H.deleteOk,
      danger: true,
      productionLabel: prod.confirmProps.productionLabel,
      ...(rows.length > 1 ? { typeToConfirm: envObj?.name || env, typeKind: "environment" as const }
        : prod.isProd ? { typeToConfirm: rows[0].hostName } : {}),
      onOk: async () => {
        await deleteHosts(env, ids);
        setSelected((prev) => prev.filter((k) => !ids.includes(String(k))));
        void message.success(H.deleted(ids.length));
        void client.invalidateQueries({ queryKey: assetKeys.hosts(env) });
        void client.invalidateQueries({ queryKey: assetKeys.nodes(env) });
      },
    });
  };

  // 页面设计 7.6：批量退役可以撤销，作为批量操作的首选；删除仍保留在后面。
  // 逐台按当前修订退役，已退役的跳过，个别失败不影响其余主机。
  const askRetire = () => {
    const rows = picked.filter((h) => h.lifecycleStatus !== "retired");
    const skipped = picked.length - rows.length;
    if (!rows.length) return;
    const prod = productionConfirmMeta(envObj, env);
    void confirm({
      title: H.retireBatchTitle(rows.length, rows[0].hostName),
      content: <>
        <p>{H.retireBatchBody}</p>
        {skipped > 0 && <p>{H.retireBatchSkip(skipped)}</p>}
        {rows.length > 1 && <p>{H.deleteNames(rows.map((h) => h.hostName))}</p>}
      </>,
      okText: H.retireOk,
      productionLabel: prod.confirmProps.productionLabel,
      ...(rows.length > 1 ? { typeToConfirm: envObj?.name || env, typeKind: "environment" as const }
        : prod.isProd ? { typeToConfirm: rows[0].hostName } : {}),
      onOk: async () => {
        const failed: string[] = [];
        let done = 0;
        for (const h of rows) {
          try {
            await setHostLifecycle(env, h.id, "retired", "", h.revision);
            done++;
          } catch {
            failed.push(h.hostName);
          }
        }
        const ids = rows.map((h) => h.id);
        setSelected((prev) => prev.filter((k) => !ids.includes(String(k))));
        if (failed.length) void message.warning(H.retireBatchPartial(done, failed));
        else void message.success(H.retiredBatch(done));
        void client.invalidateQueries({ queryKey: assetKeys.hosts(env) });
        void client.invalidateQueries({ queryKey: assetKeys.nodes(env) });
      },
    });
  };

  const hexData = useMemo(() => summarize(filtered, classify, h =>
    groupBy === "region" ? h.regionName || H.noGroup :
    groupBy === "zone" ? h.securityZoneName || H.noGroup :
    groupBy === "channel" ? labelOf(A.channel, h.channelType, "assets.channel") :
    h.businessGroup || h.topologyNode || H.noGroup), [filtered, classify, groupBy]);
  const uncertain = bad && scoped.some(h => classify(h).state === "unknown");

  const exportCsv = () => {
    downloadCsv(
      H.exportFile,
      [H.cols.name, H.cols.ip, H.cols.module, H.cols.region, H.cols.zone, H.cols.lifecycle, H.cols.channel, H.cols.os],
      filtered.map((h) => [
        h.hostName,
        h.address,
        h.businessGroup || h.topologyNode || "",
        h.regionName || "",
        h.securityZoneName || "",
        statusOf("hostLifecycle", h.lifecycleStatus).label,
        labelOf(A.channel, h.channelType, "assets.channel"),
        h.osInfo || "",
      ]),
    );
  };

  const columns: Column<Host>[] = [
    {
      key: "name",
      title: H.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `assets/hosts/${enc(r.id)}`)}>{r.hostName}</NameLink>,
    },
    { key: "ip", title: H.cols.ip, width: 132, render: (_, r) => <Mono>{r.address}</Mono> },
    { key: "mod", title: H.cols.module, width: 140, defaultHidden: true, render: (_, r) => r.businessGroup || r.topologyNode || msg.common.empty },
    { key: "reg", title: H.cols.region, width: 120, defaultHidden: true, render: (_, r) => r.regionName || msg.common.empty },
    { key: "zone", title: H.cols.zone, width: 120, defaultHidden: true, render: (_, r) => r.securityZoneName || msg.common.empty },
    {
      key: "lc",
      title: H.cols.lifecycle,
      width: 96,
      render: (_, r) => <Status domain="hostLifecycle" value={r.lifecycleStatus} />,
    },
    { key: "ch", title: H.cols.channel, width: 144, render: (_, r) => <ChannelTags host={r} /> },
    // 名称就是详情链接，不再放“详情”；最常用的“登记使用”在外，生命周期和退役收进“更多”
    {
      key: "ops",
      title: H.cols.actions,
      width: 152,
      render: (_, r) => (
        <RowActions
          max={2}
          actions={[
            canWrite && r.lifecycleStatus !== "retired" && {
              key: "use", label: H.registerUse, disabled: !!r.activeRequest, disabledReason: M.already,
              onClick: () => setEdit({ host: r, action: { kind: "use" } }),
            },
            canWrite && r.lifecycleStatus !== "active" && r.lifecycleStatus !== "retired" && {
              key: "active",
              label: H.setActive,
              onClick: () => setEdit({ host: r, action: { kind: "lifecycle", to: "active" } }),
            },
            // A-01：退役可以撤销，改回使用中即可恢复。
            canWrite && r.lifecycleStatus === "retired" && {
              key: "restore",
              label: H.restore,
              onClick: () => setEdit({ host: r, action: { kind: "lifecycle", to: "active" } }),
            },
            canWrite && r.lifecycleStatus !== "maintenance" && r.lifecycleStatus !== "retired" && {
              key: "maint",
              label: H.setMaintenance,
              onClick: () => setEdit({ host: r, action: { kind: "lifecycle", to: "maintenance" } }),
            },
            canWrite && r.lifecycleStatus !== "retired" && {
              key: "retire",
              label: H.retire,
              danger: true,
              disabled: !!r.activeRequest || !envObj,
              disabledReason: envObj ? H.retireBlocked : M.readError,
              onClick: () => setEdit({
                host: r, action: { kind: "retire", production: isProd ? envObj?.name || env : undefined },
              }),
            },
          ]}
        />
      ),
    },
  ];

  function emptyState() {
    if (state.denied) return <ForbiddenState />;
    if (hosts.isError) return <ErrorState error={hosts.error} onRetry={() => void hosts.refetch()} />;
    if (state.query.isError) return <ErrorState error={state.query.error} onRetry={() => void state.query.refetch()} />;
    if (!hosts.isSuccess || hosts.isFetching || state.query.isPending) return <Skeleton active />;
    if (state.missing) return <EmptyState title={T.missing} action={<Button size="small" onClick={() => state.select(ALL)}>{H.allHosts}</Button>} />;
    if (list.filtered) return <NoMatchState title={H.noMatch} onClear={list.reset} />;
    if (state.key !== ALL) return <EmptyState title={A.topology.business.noHosts} />;
    return <EmptyEnvironment env={env} onRetry={() => void hosts.refetch()} onEnroll={canEnroll ? () => setEnrollOpen(true) : undefined} />;
  }

  const moreMenu = [
    canEnroll ? { key: "enroll", label: H.enroll, onClick: () => setEnrollOpen(true) } : null,
    canWrite ? { key: "reclassify", label: H.reclassify, onClick: () => setReclassifyOpen(true) } : null,
    { key: "export", label: H.exportAll, onClick: exportCsv },
  ].filter(Boolean) as { key: string; label: string; onClick: () => void }[];

  const activeFilterCount = [list.filters.health, list.filters.channel, list.filters.lifecycle, list.filters.region].filter(Boolean).length;

  const toolbar: ToolbarProps = {
    search: { value: list.q, width: 184, onChange: list.setQ, placeholder: H.search },
    moreFilters: (
      <Popover
        trigger="click"
        arrow={false}
        open={filterOpen}
        onOpenChange={(next) => {
          setFilterOpen(next);
        }}
        afterOpenChange={(visible) => {
          if (visible) focusFirstFilter();
        }}
        placement="bottomLeft"
        content={(
          <div
            id={filterPanelId}
            ref={filterPanelRef}
            role="dialog"
            aria-label={msg.common.moreFilters}
            tabIndex={-1}
            onKeyDownCapture={(event) => {
              if (event.key !== "Escape") return;
              const panel = filterPanelRef.current;
              selectOpenOnEscRef.current = !!panel?.querySelector('[role="combobox"][aria-expanded="true"]');
            }}
            onKeyDown={(event) => {
              if (event.key === "Escape") {
                event.stopPropagation();
                if (selectOpenOnEscRef.current) {
                  selectOpenOnEscRef.current = false;
                  return;
                }
                event.preventDefault();
                setFilterOpen(false);
                filterTriggerRef.current?.focus({ preventScroll: true });
                return;
              }
              if (event.key === "Tab") {
                const panel = filterPanelRef.current;
                if (!panel) return;
                const items = getFocusable(panel);
                if (items.length === 0) return;
                const first = items[0];
                const last = items[items.length - 1];
                const active = document.activeElement as HTMLElement | null;
                if (event.shiftKey && (active === first || active === panel)) {
                  event.preventDefault();
                  setFilterOpen(false);
                  filterTriggerRef.current?.focus({ preventScroll: true });
                } else if (!event.shiftKey && active === last) {
                  event.preventDefault();
                  setFilterOpen(false);
                  const trigger = filterTriggerRef.current;
                  if (trigger) {
                    const all = getFocusable(document, panel);
                    const idx = all.indexOf(trigger);
                    const next = idx >= 0 ? all[idx + 1] : undefined;
                    (next ?? trigger).focus({ preventScroll: true });
                  }
                }
              }
            }}
          >
            <Flex vertical gap={12}>
              <FilterSelect
                label={L.health}
                width={240}
                value={list.filters.health}
                onChange={(v) => list.setFilter("health", v)}
                options={[{ value: "abnormal", label: L.bad }]}
              />
              <FilterSelect
                label={H.channel}
                width={240}
                value={list.filters.channel}
                onChange={(v) => list.setFilter("channel", v)}
                options={Object.entries(A.channel).map(([value, label]) => ({ value, label }))}
              />
              <FilterSelect
                label={H.lifecycle}
                width={240}
                value={list.filters.lifecycle}
                onChange={(v) => list.setFilter("lifecycle", v)}
                options={statusOptions("hostLifecycle")}
              />
              {regions.length > 0 && (
                <FilterSelect
                  label={H.region}
                  width={240}
                  value={list.filters.region}
                  onChange={(v) => list.setFilter("region", v)}
                  options={regions.map((r) => ({ value: r.id, label: r.sourceName || r.code || r.id }))}
                />
              )}
            </Flex>
          </div>
        )}
      >
        <Badge count={activeFilterCount}>
          <IconButton
            ref={filterTriggerRef}
            label={msg.common.moreFilters}
            active={activeFilterCount > 0}
            aria-expanded={filterOpen}
            aria-haspopup="dialog"
            aria-controls={filterOpen ? filterPanelId : undefined}
            onKeyDown={(event) => {
              if (!filterOpen) return;
              if (event.key === "Escape") {
                event.preventDefault();
                event.stopPropagation();
                setFilterOpen(false);
              } else if (event.key === "Tab" && !event.shiftKey) {
                event.preventDefault();
                focusFirstFilter();
              }
            }}
            icon={<ListFilter size={16} aria-hidden />}
          />
        </Badge>
      </Popover>
    ),
    filtered: list.filtered,
    onReset: list.reset,
    onRefresh: () => {
      void hosts.refetch();
      health.refresh();
      void topology.refetch();
      if (state.canRead) void masterData.refetch();
    },
    refreshing: hosts.isFetching || state.query.isFetching || health.loading,
    tools: <Segmented
        size="small"
        value={view}
        onChange={(v) => setView(v as "table" | "hex")}
        options={[
          { value: "table", label: H.viewTable },
          { value: "hex", label: H.viewHex },
        ]}
      />,
    actions: canWrite ? (
      <Space.Compact>
        <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setAddOpen(true)}>
          {H.add}
        </Button>
        <Dropdown menu={{ items: moreMenu }} trigger={["click"]}>
          <Button aria-label={H.more} title={H.more} icon={<ChevronDown size={14} aria-hidden />} />
        </Dropdown>
      </Space.Compact>
    ) : (
      <Dropdown menu={{ items: moreMenu }} trigger={["click"]}>
        <Button>
          {H.more} <ChevronDown size={14} aria-hidden />
        </Button>
      </Dropdown>
    ),
  };
  const hint = showHealth && !health.loading && (uncertain || health.hint) ? <Hint>{uncertain && L.noHealth} {health.hint}</Hint> : null;

  // A page past the end after filtering shows the last page.
  const hostPage = Math.min(list.page, Math.max(1, Math.ceil(filtered.length / list.pageSize)));
  return (
    <>
      <SplitPanel
        side={<AssetSidebar key={state.kind} state={state} />}
        phoneSideLabel={H.treeLabel}
      >
        {view === "table" && !(showHealth && (health.loading || hosts.isFetching)) && filtered.length > 0 ? (
          <DataTable<Host>
            id="assets.hosts"
            variant="bare"
            toolbar={toolbar}
            notice={hint}
            rowKey={(r) => r.id}
            columns={canWrite ? columns : columns.filter((c) => c.key !== "ops")}
            selection={canWrite ? {
              selected: picked.map((h) => h.id),
              onChange: setSelected,
              unit: H.unit,
              actions: [
                { key: "retire", label: H.retireSelected, disabled: !envObj, onClick: askRetire },
                { key: "delete", label: H.deleteSelected, danger: true, disabled: !envObj, onClick: askDelete },
              ],
            } : undefined}
            // U-06: render one page of hosts; the tree, health and hex view
            // still read the whole (at most 1,000) list.
            data={filtered.slice((hostPage - 1) * list.pageSize, hostPage * list.pageSize)}
            total={filtered.length}
            page={hostPage}
            pageSize={list.pageSize}
            onPageChange={(p, ps) => list.setPage(p, ps)}
            query={hosts}
            empty={{ title: H.emptyTitle }}
          />
        ) : (
          <Flex vertical className="hi-fill">
            <Toolbar {...toolbar} />
            {hint && <div className={s.hintPad}>{hint}</div>}
            {showHealth && (health.loading || hosts.isFetching) ? <PaneSection><Skeleton active /></PaneSection> :
            filtered.length === 0 ? emptyState() : (
              <div className={s.hexBody}>
                <div className={s.inlineRow}>
                  <Select
                    size="small"
                    value={groupBy}
                    onChange={(v) => setGroupBy(v)}
                    options={Object.entries(H.groupBy).map(([value, label]) => ({ value, label }))}
                  />
                  <span className={s.muted}>{H.badFirst}</span>
                  <Switch size="small" checked={badFirst} onChange={setBadFirst} />
                  <span className={s.muted}>{H.onlyBad}</span>
                  <Switch size="small" checked={onlyBad} onChange={setOnlyBad} />
                </div>
                <HexLegend
                  mode="node"
                  counts={hexData.counts}
                  hidden={hiddenStates}
                  onToggle={(st) => setHiddenStates((p) => (p.includes(st) ? p.filter((x) => x !== st) : [...p, st]))}
                  labels={labels}
                />
                <HexGrid
                  mode="node"
                  layoutKey={groupBy}
                  groups={hexData.groups}
                  labels={labels}
                  hidden={hiddenStates}
                  onlyBad={onlyBad}
                  badFirst={badFirst}
                  size={hexSizeFor(filtered.length)}
                  unit={H.unit}
                  badLabel={H.hexBad}
                  warnLabel={H.hexWarn}
                  ariaLabel={H.hexAria}
                  onOpen={(it) => navigate(envHref(env, `assets/hosts/${enc(it.id)}`))}
                />
              </div>
            )}
          </Flex>
        )}
      </SplitPanel>
      {canWrite && addOpen && <ConfirmProvider><AddHostDrawer
        env={env}
        regions={regions.map((r) => ({ value: r.id, label: r.sourceName || r.code || r.id }))}
        zones={zones.map((z) => ({ value: z.id, label: z.sourceName || z.code || z.id }))}
        topoOptions={(topology.data ?? []).map((n) => ({ value: n.name, label: n.name }))}
        onClose={() => setAddOpen(false)}
      /></ConfirmProvider>}
      <EnrollDrawer env={env} open={enrollOpen} onClose={() => setEnrollOpen(false)} />
      <ReclassifyModal env={env} open={reclassifyOpen} onClose={() => setReclassifyOpen(false)} />
      {canWrite && edit && <ConfirmProvider key={JSON.stringify([edit.host.id, edit.action.kind])}>
        <HostActionModal env={env} host={edit.host} action={edit.action} stale={stale} onClose={() => setEdit(undefined)} />
      </ConfirmProvider>}
    </>
  );
}

function AddHostDrawer({
  env,
  regions,
  zones,
  topoOptions,
  onClose,
}: {
  env: string;
  regions: { value: string; label: string }[];
  zones: { value: string; label: string }[];
  topoOptions: { value: string; label: string }[];
  onClose: () => void;
}) {
  const [form] = Form.useForm<HostInput>();
  const save = useHostWrite(env, form, "create", async v => {
    const hostName = v.hostName.trim();
    await createHost(env, { ...v, hostName, address: v.address.trim() });
    return H.addDone(hostName);
  }, onClose);
  return (
    <FormDrawer open size={480} title={H.addTitle} submitText={H.add} submitting={save.busy}
      onClose={save.close} onSubmit={() => form.submit()} dirty={save.dirty}
      extraFooter={save.error && <div className={fieldStyle.drawerError}>{save.error}</div>}>
      <Form {...save.formProps} layout="vertical" initialValues={{ lifecycleStatus: "active" }}>
        <Form.Item name="hostName" label={H.form.hostName} extra={save.hasError("hostName") ? undefined : M.nameHint}
          rules={[{ required: true, whitespace: true, message: H.form.required(H.form.hostName) },
            { max: 64, message: M.nameLength }, { pattern: /^[A-Za-z0-9_.-]+$/, message: M.nameError }]}>
          <Input maxLength={64} autoFocus spellCheck={false} />
        </Form.Item>
        <Form.Item
          name="address"
          label={H.form.address}
          rules={[{ required: true, validator: (_, v: string) => (isValidIpAddress(v ?? "") ? Promise.resolve() : Promise.reject(new Error(H.form.invalidIp))) }]}
        >
          <Input maxLength={64} />
        </Form.Item>
        <Form.Item name="lifecycleStatus" label={H.form.lifecycle}>
          <Select options={["planned", "active", "maintenance"].map((value) => ({ value, label: A.lifecycle[value] }))} />
        </Form.Item>
        <Form.Item name="regionId" label={H.form.region} extra={save.hasError("regionId") ? undefined : H.form.regionHelp}>
          <Select allowClear placeholder={H.form.none} options={regions} />
        </Form.Item>
        <Form.Item name="securityZoneId" label={H.form.zone}>
          <Select allowClear placeholder={H.form.none} options={zones} />
        </Form.Item>
        <Form.Item name="businessGroup" label={H.form.business}>
          <Select allowClear showSearch placeholder={H.form.none} options={topoOptions} />
        </Form.Item>
        <Form.Item name="description" label={H.form.description}>
          <Input.TextArea rows={3} maxLength={500} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
