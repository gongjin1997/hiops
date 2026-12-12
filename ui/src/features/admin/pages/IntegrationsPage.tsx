// 集成配置（DESIGN.md 7.10，P3）：左栏分组导航承载 8 个配置分区，每项右侧一个状态点（未配置、已配置未测试、测试通过、测试失败）。
// 不另设“状态总览”：状态直接挂在导航上，测试连接和结果在各分区里；旧地址 overview 转到对象存储。
import { Navigate, useParams } from "react-router";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { NotFound } from "@/components/Guard/Guard";
import { SectionNav } from "@/components/Info/Info";
import type { Tone } from "@/lib/status";
import { usePageCrumbs } from "@/lib/page/meta";
import { useIntegrationsStatus } from "../api";
import { integrationTone } from "../util";
import {
  IntegrationsSaltSection,
  IntegrationsSSOSection,
  IntegrationsUpstreamsSection,
} from "../sections/IntegrationsPlatformSection";
import {
  IntegrationsRuntimeSection,
  IntegrationsSecuritySection,
} from "../sections/IntegrationsSecurityRuntimeSection";
import {
  IntegrationsDeliverySection,
  IntegrationsRegistrySection,
  IntegrationsStorageSection,
} from "../sections/IntegrationsStorageSection";

const T = msg.admin.integrations.tabs;
const SL = msg.admin.common.statusLabels;
const SECTIONS = ["storage", "registry", "delivery", "salt", "upstreams", "sso", "security", "runtime"] as const;
type IntegrationSection = (typeof SECTIONS)[number];
const base = "/console/admin/integrations";

// 分区对应的集成状态键；对象存储一个分区管两个连接（平台默认、软件仓库），取更需要处理的那个。
const STATUS_KEYS: Record<IntegrationSection, string[]> = {
  storage: ["storage", "softwareStorage"],
  registry: ["registry"],
  delivery: ["delivery"],
  salt: ["salt"],
  upstreams: ["upstreams"],
  sso: ["sso"],
  security: ["security"],
  runtime: ["runtime"],
};
const RANK: Record<string, number> = { test_failed: 3, configured_untested: 2, configured_tested: 1, unconfigured: 0 };

export function IntegrationsPage() {
  const { section = "storage" } = useParams();
  const status = useIntegrationsStatus();
  const known = SECTIONS.includes(section as IntegrationSection);
  const sec = section as IntegrationSection;

  usePageCrumbs([known && { label: T[sec] }]);

  if (section === "overview") return <Navigate to={`${base}/storage`} replace />;
  if (!known) return <NotFound />;

  const statusOf = (key: IntegrationSection): { tone: Tone; label: string } | undefined => {
    const all = status.data?.integrations;
    if (!all) return undefined;
    const found = STATUS_KEYS[key].map((k) => all[k]?.status).filter((x): x is string => !!x);
    if (found.length === 0) return undefined;
    // 有一个连接测试失败或未测试就按它显示；都没配才算未配置；配了的都通过才算通过。
    const worst = found.reduce((a, b) => ((RANK[b] ?? 0) > (RANK[a] ?? 0) ? b : a));
    return { tone: integrationTone(worst), label: SL[worst] ?? worst };
  };
  const item = (key: IntegrationSection) => ({ key, label: T[key], to: `${base}/${key}`, status: statusOf(key) });

  return (
    <SplitCard>
      <Pane width="side">
        <SectionNav
          label={msg.shell.nav["admin.integrations"]}
          active={sec}
          groups={[
            { items: [item("storage"), item("registry"), item("delivery"), item("salt"), item("upstreams")] },
            { items: [item("sso"), item("security"), item("runtime")] },
          ]}
        />
      </Pane>
      <Pane>
        {sec === "storage" && <IntegrationsStorageSection />}
        {sec === "registry" && <IntegrationsRegistrySection />}
        {sec === "delivery" && <IntegrationsDeliverySection />}
        {sec === "salt" && <IntegrationsSaltSection />}
        {sec === "upstreams" && <IntegrationsUpstreamsSection />}
        {sec === "sso" && <IntegrationsSSOSection />}
        {sec === "security" && <IntegrationsSecuritySection />}
        {sec === "runtime" && <IntegrationsRuntimeSection />}
      </Pane>
    </SplitCard>
  );
}
