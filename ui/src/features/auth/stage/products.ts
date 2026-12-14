// 登录页动画的内容（D31）：Hand Infra 的基础服务、汉得产品、用户场景，以及产品亮起时讲的“寓意”连到谁。
// 产品图标取自汉得官网的产品菜单（www.hand-china.com，2026-12），只做了无损精简；名称、一句话说明和寓意在 i18n
// （msg.auth.stage），寓意按官网各产品页的介绍概括。
import hzero from "./products/hzero.svg?raw";
import feida from "./products/feida.svg?raw";
import kuncang from "./products/kuncang.svg?raw";
import hai from "./products/hai.svg?raw";
import hone from "./products/hone.svg?raw";
import jeestar from "./products/jeestar.svg?raw";
import kingpaas from "./products/kingpaas.svg?raw";
import hmdp from "./products/hmdp.svg?raw";
import onekeeper from "./products/onekeeper.svg?raw";
import hippius from "./products/hippius.svg?raw";

export type InfraId = "cloud" | "ai" | "native" | "devops" | "database" | "cache" | "storage" | "network";
export type SiteId = "hq" | "factory" | "store" | "mobile";
export type ProductId = "hzero" | "feida" | "kuncang" | "hai" | "hone" | "jeestar" | "kingpaas" | "hmdp" | "onekeeper" | "hippius";

/** 基础服务按搭建顺序排（与 timeline.ts 的 INFRA_START 对应）：AI 基础设施最后登场。 */
export const INFRA: readonly InfraId[] = ["network", "cloud", "database", "cache", "storage", "native", "devops", "ai"];

/** 用户场景，从左到右站在平台左前方。 */
export const SITES: readonly SiteId[] = ["hq", "factory", "store", "mobile"];

/** 亮起时连到哪里：基础服务、其他产品、用户场景。inbound 表示数据流向产品（汇聚），否则从产品流出。 */
export type Ties = {
  infra?: readonly InfraId[];
  products?: readonly ProductId[];
  sites?: readonly SiteId[];
  inbound?: boolean;
  /** 行狼：亮起时一圈扫描波扫过整个平台。 */
  scan?: boolean;
};

/**
 * slot：在产品层圆环上的位置。0 在画面前方偏左，画面上顺时针绕一圈到 8（前方偏右），4 在正后方；H-ZERO 在圆心（-1）。
 * 产品按 slot 的顺序升起；位置尽量挨着它连到的基础服务和场景，连线短、不乱。
 */
export type ProductArt = { id: ProductId; svg: string; slot: number; ties: Ties };

export const PRODUCTS: readonly ProductArt[] = [
  { id: "hzero", svg: hzero, slot: -1, ties: { products: ["feida", "kingpaas"], infra: ["native", "database"] } },
  { id: "feida", svg: feida, slot: 1, ties: { products: ["hzero"], infra: ["devops"] } },
  { id: "kuncang", svg: kuncang, slot: 6, ties: { infra: ["cloud", "native", "storage", "network"] } },
  { id: "hai", svg: hai, slot: 2, ties: { infra: ["ai", "database"] } },
  { id: "hone", svg: hone, slot: 5, ties: { infra: ["database", "cache", "storage"], inbound: true } },
  { id: "jeestar", svg: jeestar, slot: 7, ties: { products: ["hzero", "hmdp", "hone", "hippius"], infra: ["network"] } },
  { id: "kingpaas", svg: kingpaas, slot: 0, ties: { products: ["hzero"], sites: ["hq", "factory", "store", "mobile"] } },
  { id: "hmdp", svg: hmdp, slot: 3, ties: { infra: ["database"], products: ["hone", "jeestar"] } },
  { id: "onekeeper", svg: onekeeper, slot: 4, ties: { infra: INFRA, scan: true } },
  { id: "hippius", svg: hippius, slot: 8, ties: { sites: ["mobile"], infra: ["devops"] } },
];

/** 一次亮起最多连几条线（行狼连全部八种基础服务）。 */
export const MAX_TIES = Math.max(...PRODUCTS.map((p) => (p.ties.infra?.length ?? 0) + (p.ties.products?.length ?? 0) + (p.ties.sites?.length ?? 0)));

/** 不经网络就能显示的图标地址（CSP 允许 data:）。图标是矢量的，任何缩放都清晰。 */
export const svgDataUrl = (svg: string): string => `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
