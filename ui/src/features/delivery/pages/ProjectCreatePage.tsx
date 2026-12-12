// 新建交付工程（DESIGN.md 7.3，P5）：选择场景、目标产品版本与工程信息，创建后进入步骤工作台。
// 两栏（D25）：右边摘要栏写这个场景会经过哪些步骤、选中的版本里有什么（服务分层、制品、参数、签名）。
import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router";
import { Button, Form, Input, Select } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { OptionCards } from "@/components/Choice/Choice";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { AsideSection, FormColumns, NumberedSteps } from "@/components/Overlay/Forms";
import { StatusDot } from "@/components/Status/Status";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatTime } from "@/lib/format";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { createProject, deliveryKeys, useEnvVersions, useLiveInventory, useProductVersion, useScenarios } from "../api";
import { tierOrder } from "../util";
import s from "../delivery.module.css";

const D = msg.delivery;
const C = D.create;

interface CreateFormValues {
  name: string;
  targetVersionId?: string;
  product?: string;
  description?: string;
}

export function ProjectCreatePage() {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const [form] = Form.useForm<CreateFormValues>();
  const [scenario, setScenario] = useState("deploy");
  const pickedId = Form.useWatch("targetVersionId", form);
  const picked = useProductVersion(pickedId || undefined);
  const tierCounts = useMemo(() => {
    const m = new Map<string, number>();
    for (const sv of picked.data?.services ?? []) m.set(sv.tier, (m.get(sv.tier) ?? 0) + 1);
    return [...m.entries()].sort(([a], [b]) => tierOrder(a) - tierOrder(b));
  }, [picked.data]);

  const scenarios = useScenarios(env);
  const versions = useEnvVersions(env);
  const inventory = useLiveInventory(env, "", "", scenario === "upgrade" || scenario === "rollback" || scenario === "dialingTest");

  const liveVersionSet = useMemo(() => {
    const out = new Set<string>();
    for (const it of inventory.data ?? []) {
      if (it.version) out.add(it.version);
    }
    return out;
  }, [inventory.data]);

  const liveProducts = useMemo(() => {
    const out = new Set<string>();
    for (const it of inventory.data ?? []) if (it.product) out.add(it.product);
    for (const v of versions.data ?? []) if (v.product) out.add(v.product);
    return [...out];
  }, [inventory.data, versions.data]);

  const scenarioCards = useMemo(() => {
    const list = scenarios.data ?? [];
    if (list.length > 0) {
      return list.map((sc) => ({ value: sc.code, title: sc.label, description: sc.description }));
    }
    return Object.entries(D.scenario).map(([value, title]) => ({ value, title, description: D.scenarioDesc[value] }));
  }, [scenarios.data]);

  const needsVersion = scenario === "deploy" || scenario === "upgrade" || scenario === "scaleOut";

  const versionOptions = useMemo(() => {
    return (versions.data ?? []).map((v) => {
      const upgradeBlocked =
        scenario === "upgrade" &&
        liveVersionSet.size > 0 &&
        (v.upgradeFrom?.length ?? 0) > 0 &&
        ![...liveVersionSet].some((lv) => v.upgradeFrom?.includes(lv));
      return {
        value: v.id,
        disabled: upgradeBlocked,
        label: `${v.product} · ${v.version} (${v.signedVerified ? C.signed : C.unsigned})`,
        meta: v,
        upgradeBlocked,
      };
    });
  }, [versions.data, scenario, liveVersionSet]);

  const create = useAction(
    (v: CreateFormValues) => {
      const chosen = (versions.data ?? []).find((x) => x.id === v.targetVersionId);
      const product = chosen?.product || v.product || liveProducts[0] || "";
      return createProject(env, {
        name: v.name.trim(),
        product,
        scenario,
        targetVersionId: needsVersion ? v.targetVersionId : undefined,
        description: (v.description ?? "").trim(),
      });
    },
    {
      invalidate: [deliveryKeys.projects(env)],
      success: C.created,
      form,
      onSuccess: (proj) => navigate(envHref(env, `delivery/projects/${enc(proj.id)}`)),
    },
  );

  const submit = async () => {
    const v = await form.validateFields();
    await create.mutateAsync(v);
  };

  return (
    <Card fill>
      <CardHead title={D.list.newProject} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <>
              <AsideSection title={C.flowTitle}>
                <NumberedSteps items={(C.flow[scenario] ?? []).map(([stage, detail]) => ({ key: stage, title: stage, detail }))} />
                <span className={s.muted}>{C.flowNote}</span>
              </AsideSection>
              {needsVersion ? (
                <AsideSection title={C.versionTitle}>
                  {picked.data ? (
                    <Descriptions
                      columns={2}
                      items={[
                        { label: C.versionFacts.product, value: picked.data.product },
                        { label: C.versionFacts.version, value: picked.data.version },
                        {
                          label: C.versionFacts.signature,
                          value: (
                            <StatusDot tone={picked.data.signedVerified ? "success" : "neutral"} small>
                              {picked.data.signedVerified ? C.signed : C.unsigned}
                            </StatusDot>
                          ),
                        },
                        { label: C.versionFacts.importedAt, value: formatTime(picked.data.createdAt) },
                        {
                          label: C.versionFacts.services,
                          value: tierCounts.length ? tierCounts.map(([t, n]) => C.tierCount(t, n)).join(msg.common.listSep) : msg.common.empty,
                          span: "all",
                        },
                        { label: C.versionFacts.artifacts, value: C.countOf(picked.data.artifacts?.length ?? 0) },
                        { label: C.versionFacts.params, value: C.countOf(picked.data.parameters?.length ?? 0) },
                      ]}
                    />
                  ) : (
                    <span className={s.muted}>{C.versionPick}</span>
                  )}
                </AsideSection>
              ) : (
                <AsideSection title={C.versionSourceTitle}>
                  <span className={s.muted}>{scenario === "rollback" ? C.versionRollback : C.versionFromLedger}</span>
                </AsideSection>
              )}
            </>
          }
        >
          <Notice
            type="info"
            action={<Link to={envHref(env, "delivery/versions")}>{C.importVersion}</Link>}
          >
            {C.notice}
          </Notice>

          <Form form={form} layout="vertical">
            <Form.Item label={C.scenario}>
              <OptionCards label={C.scenario} columns={3} options={scenarioCards} value={scenario} onChange={setScenario} />
            </Form.Item>

            <Form.Item
              name="name"
              label={C.name}
              rules={[
                { required: true, message: C.nameRequired },
                { max: 256, message: C.nameTooLong },
              ]}
            >
              <Input />
            </Form.Item>

            {needsVersion ? (
              <Form.Item
                name="targetVersionId"
                label={C.version}
                rules={[{ required: true, message: C.versionRequired }]}
              >
                <Select
                  showSearch
                  optionFilterProp="label"
                  placeholder={C.versionPlaceholder}
                  loading={versions.isLoading}
                  notFoundContent={C.noVersions}
                  options={versionOptions.map((o) => ({
                    value: o.value,
                    label: o.label,
                    disabled: o.disabled,
                  }))}
                  optionRender={(opt) => {
                    const item = versionOptions.find((x) => x.value === opt.value);
                    if (!item) return opt.label;
                    return (
                      <div>
                        <div className={s.strong}>
                          {item.meta.product} · {item.meta.version}
                        </div>
                        <div className={s.muted}>
                          <StatusDot tone={item.meta.signedVerified ? "success" : "neutral"} small>
                            {item.meta.signedVerified ? C.signed : C.unsigned}
                          </StatusDot>{" "}
                          · {C.importedAt(formatTime(item.meta.createdAt))}
                          {item.upgradeBlocked && ` · ${C.cannotUpgrade}`}
                        </div>
                      </div>
                    );
                  }}
                />
              </Form.Item>
            ) : (
              <Form.Item name="product" label={C.product}>
                <Select allowClear showSearch options={liveProducts.map((p) => ({ value: p, label: p }))} />
              </Form.Item>
            )}

            <Form.Item name="description" label={C.description}>
              <Input.TextArea rows={3} />
            </Form.Item>
          </Form>
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "delivery/projects"))}>{msg.common.cancel}</Button>
        <Button type="primary" loading={create.isPending} onClick={() => void submit()}>
          {C.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
