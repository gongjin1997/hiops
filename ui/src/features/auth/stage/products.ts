// 登录页动画里的汉得产品（D31）。图标取自汉得官网的产品菜单（www.hand-china.com，2026-12），只做了无损精简；
// 名称和一句话说明在 i18n（msg.auth.stage.products）。第一个是 H-ZERO，放在中心，其余围成一圈。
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

export type ProductId = "hzero" | "feida" | "kuncang" | "hai" | "hone" | "jeestar" | "kingpaas" | "hmdp" | "onekeeper" | "hippius";

export type ProductArt = { id: ProductId; svg: string };

export const PRODUCTS: readonly ProductArt[] = [
  { id: "hzero", svg: hzero },
  { id: "feida", svg: feida },
  { id: "kuncang", svg: kuncang },
  { id: "hai", svg: hai },
  { id: "hone", svg: hone },
  { id: "jeestar", svg: jeestar },
  { id: "kingpaas", svg: kingpaas },
  { id: "hmdp", svg: hmdp },
  { id: "onekeeper", svg: onekeeper },
  { id: "hippius", svg: hippius },
];

export type InfraId = "compute" | "database" | "storage" | "network" | "cluster";

/** 基础服务的顺序（与 timeline.ts 的 INFRA_START 对应）。 */
export const INFRA: readonly InfraId[] = ["compute", "database", "storage", "network", "cluster"];

/** 不经网络就能显示的图标地址（静态图用；CSP 允许 data:）。 */
export const svgDataUrl = (svg: string): string => `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
