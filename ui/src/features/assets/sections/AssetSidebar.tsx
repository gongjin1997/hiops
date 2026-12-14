import { useEffect, useMemo, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { Form, Input, Segmented, Select } from "antd";
import { SideTree } from "@/components/SideTree/SideTree";
import { Notice } from "@/components/Notice/Notice";
import { LinkButton } from "@/components/IconButton/IconButton";
import { FormDrawer } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import { usePermissions } from "@/lib/auth";
import { envHref } from "@/lib/env";
import { errorText, useAction } from "@/lib/query/action";
import { assetKeys, createTopologyNode, useHosts, useMasterData, useTopology,
  type TopologyNode } from "../api";
import { ALL, assetTree, type TreeKind } from "../assetTree";
import M from "../treeMessages.json";

const T = msg.assets.topology;
const B = T.business;
const H = msg.assets.hosts;

// 环境切换会保留查询串，节点选择只对所在环境有效。
export function useAssetTree(env: string, tab?: TreeKind) {
  const [sp, setSp] = useSearchParams();
  const stale = sp.has("treeEnv") && sp.get("treeEnv") !== env;
  const kind: TreeKind = tab ?? (!stale && sp.get("tree") === "resource" ? "resource" : "business");
  const key = stale ? ALL : sp.get("node") || ALL;
  const perms = usePermissions(env);
  const canRead = !perms.error && perms.has("config.item:read");
  const denied = kind === "resource" && !canRead;
  const hosts = useHosts(env);
  const topology = useTopology(env, !tab || tab === "business");
  const master = useMasterData(env, canRead && (!tab || tab === "resource"));
  const query = kind === "business" ? topology : master;
  const tree = useMemo(() => assetTree(kind, !topology.isError ? topology.data ?? [] : [],
    canRead && !master.isError ? master.data ?? [] : [], !hosts.isError ? hosts.data ?? [] : []),
    [kind, topology.data, topology.isError, master.data, master.isError, hosts.data, hosts.isError, canRead]);
  const selected = tree.byKey.get(key);
  const missing = !denied && !query.isLoading && !query.isError && !selected;
  const filtered = useMemo(() => {
    if (hosts.isError || denied || (key !== ALL && (query.isError || !query.data || !selected))) return [];
    return key === ALL ? hosts.data ?? [] : (hosts.data ?? []).filter(h => selected?.hostIds.has(h.id));
  }, [denied, key, query.isError, query.data, selected, hosts.data, hosts.isError]);

  const select = (id: string, next = kind) => {
    const params = new URLSearchParams(sp);
    if (id === ALL) params.delete("node");
    else params.set("node", id);
    if (!tab && next === "resource") params.set("tree", next);
    else params.delete("tree");
    if (params.has("node") || params.has("tree")) params.set("treeEnv", env);
    else params.delete("treeEnv");
    params.delete("page");
    params.delete("before");
    setSp(params, { replace: true });
  };
  useEffect(() => {
    if (!stale && (sp.has("treeEnv") || (!sp.has("node") && !sp.has("tree")))) return;
    const next = new URLSearchParams(sp);
    if (stale) {
      for (const key of ["tree", "node", "treeEnv", "page", "before", "region"]) next.delete(key);
    } else next.set("treeEnv", env);
    setSp(next, { replace: true });
  }, [env, stale, sp, setSp]);

  return { env, tab, kind, key, selected, filtered, query, hosts, topology, master, tree, denied, canRead, missing, select };
}

type TreeState = ReturnType<typeof useAssetTree>;

export function AssetSidebar({ state }: { state: TreeState }) {
  const { env, tab, kind, query, hosts, key, select, denied, missing, tree } = state;
  const business = kind === "business";
  const perms = usePermissions(env);
  const navigate = useNavigate();
  const mounted = useRef(true);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  const canWrite = business && !perms.error && perms.has("cmdb.asset:write") && !query.isError;
  const canMaintain = !business && !denied && !query.isError && perms.has("config.masterdata:write");
  const [parent, setParent] = useState<TopologyNode | null>();
  const [revision, resetSearch] = useState(0);
  const [form] = Form.useForm<{ name: string; level: string; description?: string }>();
  const create = useAction(
    (v: { name: string; level: string; description?: string }) => createTopologyNode(env, {
      name: v.name.trim(), level: v.level, description: v.description?.trim(), parentId: parent?.id,
    }), {
      invalidate: [assetKeys.topology(env)], success: B.added, errorToast: false,
      onSuccess: saved => {
        if (!mounted.current) return;
        setParent(undefined);
        resetSearch(n => n + 1);
        select("biz:" + encodeURIComponent(saved.id));
      },
    });
  const add = (item: TopologyNode | null) => {
    if (!canWrite) return;
    create.reset();
    setParent(item);
  };
  const label = business ? T.tabs.business : T.tabs.resource;
  return <>
    <SideTree key={revision} hidden={denied || query.isError} countText={B.hostCount} label={tab ? label : H.treeLabel} root={tree.root} selected={key}
      onSelect={id => select(id)} busy={query.isFetching || hosts.isFetching}
      head={!tab && <Segmented block value={kind} onChange={v => select(ALL, v as TreeKind)}
        options={[{ value: "business", label: H.treeBusiness }, { value: "resource", label: H.treeResource }]} />}
      placeholder={business ? B.search : T.resource.search}
      noMatch={business ? B.noMatch : T.resource.noMatch}
      notice={denied ? <Notice type="warning">{M.noRead}</Notice> : query.isError ?
        <Notice type="error" action={<LinkButton onClick={() => void query.refetch()}>{msg.common.retry}</LinkButton>}>{M.retry}</Notice> :
        <>
          {missing && <Notice type="warning">{M.missing}</Notice>}
          {tree.unresolved && <Notice type="warning">{M.disconnected}</Notice>}
          {tree.ambiguous && <Notice type="warning">{M.ambiguous}</Notice>}
        </>}
      create={canWrite ? { label: B.add, onClick: () => add(null) } : undefined}
      menu={id => {
        const item = tree.byKey.get(id);
        if (canMaintain && item?.resource && item.resource.appId !== "cmdb_system") return [{
          key: "maintain", label: M.maintain,
          onClick: () => navigate(envHref(env, "config/master-data?q=" + encodeURIComponent(item.label))),
        }];
        const record = item?.business;
        // 当前列表不提供完整依赖证明，不能依据可见子项或过滤结果开放删除。
        if (!canWrite || !record?.id || record.appid === "cmdb_system" || record.level === "module") return [];
        return [{ key: "child", label: B.addChild, onClick: () => add(record) }];
      }} />
    {canWrite && parent !== undefined && <FormDrawer open size={480} title={parent ? B.addChildTitle(parent.name) : B.addTitle}
      submitText={B.add} submitting={create.isPending} error={create.error ? errorText(create.error) : undefined}
      onClose={() => setParent(undefined)} onSubmit={() => form.submit()}>
      <Form form={form} preserve={false} layout="vertical" onFinish={v => create.mutate(v)}
        initialValues={{ level: !parent ? "business" : parent.level === "business" ? "cluster" : "module" }}>
        <Form.Item name="name" label={B.name} rules={[{ required: true, whitespace: true }]}><Input maxLength={64} /></Form.Item>
        <Form.Item name="level" label={B.level}>
          <Select options={Object.entries(B.levels).map(([value, label]) => ({ value, label }))} />
        </Form.Item>
        <Form.Item name="description" label={B.description}><Input.TextArea rows={3} maxLength={500} /></Form.Item>
      </Form>
    </FormDrawer>}
  </>;
}
