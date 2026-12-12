// 集成配置（DESIGN.md 7.10，P3）：使用左栏分组导航承载 9 个配置分区，避免顶部超过 6 个页签。
import { useParams } from "react-router";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { NotFound } from "@/components/Guard/Guard";
import { SectionNav } from "@/components/Info/Info";
import { usePageCrumbs } from "@/lib/page/meta";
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
  IntegrationsOverviewSection,
  IntegrationsRegistrySection,
  IntegrationsStorageSection,
} from "../sections/IntegrationsStorageSection";

const T = msg.admin.integrations.tabs;
const SECTIONS = ["overview", "storage", "registry", "delivery", "salt", "upstreams", "sso", "security", "runtime"] as const;
type IntegrationSection = (typeof SECTIONS)[number];

export function IntegrationsPage() {
  const { section = "overview" } = useParams();
  const known = SECTIONS.includes(section as IntegrationSection);
  const sec = section as IntegrationSection;

  usePageCrumbs([known && sec !== "overview" && { label: T[sec] }]);

  if (!known) return <NotFound />;

  const base = "/console/admin/integrations";

  return (
    <SplitCard>
      <Pane width="side">
        <SectionNav
          label={msg.shell.nav["admin.integrations"]}
          active={sec}
          groups={[
            { items: [{ key: "overview", label: T.overview, to: `${base}/overview` }] },
            {
              items: [
                { key: "storage", label: T.storage, to: `${base}/storage` },
                { key: "registry", label: T.registry, to: `${base}/registry` },
                { key: "delivery", label: T.delivery, to: `${base}/delivery` },
                { key: "salt", label: T.salt, to: `${base}/salt` },
                { key: "upstreams", label: T.upstreams, to: `${base}/upstreams` },
              ],
            },
            {
              items: [
                { key: "sso", label: T.sso, to: `${base}/sso` },
                { key: "security", label: T.security, to: `${base}/security` },
                { key: "runtime", label: T.runtime, to: `${base}/runtime` },
              ],
            },
          ]}
        />
      </Pane>
      <Pane>
        {sec === "overview" && <IntegrationsOverviewSection />}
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
