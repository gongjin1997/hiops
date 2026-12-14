// 登录页左侧的动画（DESIGN.md 7.9、D31）：Hand Infra 团队搭建基础服务 → 汉得产品建在上面 → 服务用户。
// 等轴测正交相机，像素风，不画人物。下层平台上是八种基础服务和中心枢纽，右前侧面是 HAND INFRA 点阵标牌；
// 上层半透明圆盘是产品层：H-ZERO 居中，其余产品围成一圈，图标是叠在画布上的矢量图（不画底板）；
// 平台左前方站着四种用户场景，数据从产品层流过去。讲完之后进入空闲：产品轮流亮起，卡片讲它的寓意，
// 连线亮到它依赖的基础服务、协作的产品和服务的场景。
// 只由 LoginStage 在宽屏、可用 WebGL 时按需加载；减少动态效果时只画一帧；机器跑不动时先降画质，再停在讲完后的一帧。
import {
  BoxGeometry, CylinderGeometry, DirectionalLight, DoubleSide, Group, HemisphereLight, Mesh, OrthographicCamera, PCFShadowMap,
  PlaneGeometry, QuadraticBezierCurve3, RingGeometry, Scene, ShadowMaterial, TorusGeometry, Vector3, WebGLRenderer,
} from "three";
import { buildCore, buildInfra } from "./infra";
import { createKit, solid } from "./kit";
import { DotPath } from "./paths";
import { buildPlatform } from "./platform";
import { INFRA, MAX_TIES, SITES, type InfraId, type ProductArt, type ProductId, type SiteId } from "./products";
import { buildSite, SITE_RADIUS } from "./sites";
import * as TL from "./timeline";
import { pixel } from "./voxel";

export type Insets = { top: number; right: number; bottom: number; left: number };

export type SceneOptions = {
  canvas: HTMLCanvasElement;
  host: HTMLElement;
  products: readonly ProductArt[];
  /** 叠在画布上的元素，键是 infra:<id>、site:<id>、icon:<id>、card:<id>。场景每帧更新它们的位置和透明度。 */
  labels: Map<string, HTMLElement>;
  /** 画面四周要让出的空间（CSS 像素），例如顶部的三幕说明。 */
  insets: () => Insets;
  reducedMotion: boolean;
  onAct: (act: number) => void;
  onReady: () => void;
  onFail: () => void;
};

export type LoginScene = {
  /** 跳到某一时刻并画一帧，不再播放（开发时截图用）。 */
  seek(t: number): void;
  dispose(): void;
};

const EL = (30 * Math.PI) / 180;
const AZ = Math.PI / 4;
/** 平台边长、厚度（米），顶面在 y = 0。 */
const SIZE = 11;
const SLAB = 1;
const GROUND = -SLAB;
/** 地块中心到平台中心的距离、地块边长。 */
const L = 3.4;
const PAD = 2.7;
/** 产品层的高度、半径，产品围成的圈的半径。 */
const LAYER_Y = 6.2;
const DISC_R = 4.6;
const RING_R = 3.7;
/** 图标边长（米）和图标中心离产品层的高度：环上的、H-ZERO 的。 */
const ICON = 1.05;
const CORE_ICON = 1.3;
const ICON_LIFT = 0.75;
const CORE_LIFT = 0.85;
/** 用户场景在平台左前方站成一排。 */
const SITE_Z = 7;
const SITE_X = [-4.2, -1.4, 1.4, 4.2] as const;
/** 大屏上不无限放大：每米最多多少像素。 */
const MAX_UNIT = 64;
/** 卡片离图标、离画面边缘的距离（CSS 像素）。 */
const CARD_GAP = 10;
const CARD_EDGE = 12;

type XZ = readonly [number, number];
// 高的放在左右两个角上（AI 基础设施、云平台），矮的云原生放在后角，正好在产品层下面
const LOT: Record<InfraId, XZ> = {
  cloud: [L, -L],
  ai: [-L, L],
  native: [-L, -L],
  devops: [0, L],
  database: [-L, 0],
  cache: [L, L],
  storage: [0, -L],
  network: [L, 0],
};
/** 后角的名字放在模型上方（前方是中心枢纽）；其余放在地块前角。 */
const TAG_ABOVE: InfraId = "native";

const frac = (x: number) => x - Math.floor(x);
const clamp = (x: number, lo: number, hi: number) => Math.min(Math.max(x, lo), Math.max(lo, hi));

/** 创建场景并开始播放。WebGL 不可用时抛错（由调用方改用静态图）。 */
export function createLoginScene(o: SceneOptions): LoginScene {
  const renderer = new WebGLRenderer({ canvas: o.canvas, antialias: true, alpha: true, powerPreference: "low-power" });
  renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
  renderer.setClearColor(0x000000, 0);
  renderer.shadowMap.enabled = true;
  renderer.shadowMap.type = PCFShadowMap;

  const kit = createKit();
  const scene = new Scene();
  const camera = new OrthographicCamera(-10, 10, 10, -10, 0.1, 200);

  // 光：天空光打底，一盏右前上方的平行光投影，方块像标志一样分出三档明暗（顶面最亮、左面中、右面暗）
  scene.add(new HemisphereLight(kit.color("color-bg-container"), kit.color("color-fill-3"), 1.7));
  const sun = new DirectionalLight(kit.color("color-bg-container"), 2.3);
  sun.position.set(5, 14, 9);
  sun.castShadow = true;
  sun.shadow.mapSize.set(2048, 2048);
  sun.shadow.radius = 3;
  sun.shadow.bias = -0.0004;
  sun.shadow.normalBias = 0.02;
  Object.assign(sun.shadow.camera, { left: -13, right: 13, top: 13, bottom: -13, near: 1, far: 42 });
  scene.add(sun, sun.target);

  // 地面只接影子，底色交给页面背景
  const ground = new Mesh(kit.own(new PlaneGeometry(80, 80)), kit.own(new ShadowMaterial({ color: kit.color("color-primary"), opacity: 0.1 })));
  ground.rotation.x = -Math.PI / 2;
  ground.position.y = GROUND;
  ground.receiveShadow = true;
  scene.add(ground);

  const world = new Group();
  scene.add(world);

  // —— 第一幕：平台、标牌、八种基础服务、中心枢纽、走线 ——
  const platform = buildPlatform(kit, SIZE, SLAB, [...INFRA.map((id) => LOT[id]), [0, 0]], PAD);
  world.add(platform.group);

  const modules = INFRA.map((id) => {
    const m = buildInfra(kit, id);
    const [x, z] = LOT[id];
    m.group.position.set(x, 0.06, z);
    m.group.visible = false;
    world.add(m.group);
    // 被亮起的产品连到时，地块四周亮一圈
    const ring = new Mesh(kit.geo("lot-ring", () => new RingGeometry(1.9, 2.0, 4, 1, Math.PI / 4)), kit.fade("color-accent", 0));
    ring.rotation.x = -Math.PI / 2;
    ring.position.set(x, 0.07, z);
    world.add(ring);
    return { model: m, ring };
  });
  const core = buildCore(kit);
  core.group.position.y = 0.06;
  core.group.visible = false;
  world.add(core.group);

  const traceGeo = kit.geo("trace", () => new BoxGeometry(1, 0.02, 0.07));
  const traces = INFRA.map((id, i) => {
    const [x, z] = LOT[id];
    const holder = new Group();
    holder.position.set(x, 0.07, z);
    // 局部 +x 指向平台中心
    holder.rotation.y = Math.atan2(z, -x);
    const strip = new Mesh(traceGeo, kit.basic("color-accent-border"));
    const packet = pixel(kit, i % 2 ? "chart-3" : "color-accent", true, 0.5);
    holder.add(strip, packet);
    holder.visible = false;
    world.add(holder);
    return { holder, strip, packet, len: Math.hypot(x, z) };
  });

  // —— 第二幕：光柱、产品层、产品 ——
  const coreBeamFrom = new Vector3(0, 0.06 + core.top, 0);
  const coreBeamTo = new Vector3(0, LAYER_Y - 0.05, 0);
  const coreBeam = new Mesh(kit.geo("core-beam", () => new CylinderGeometry(0.06, 0.06, 1, 10)), kit.basic("color-accent"));
  coreBeam.visible = false;
  world.add(coreBeam);
  const coreBits = [0, 1, 2].map(() => {
    const b = pixel(kit, "color-brand-light", true, 0.9);
    b.visible = false;
    world.add(b);
    return b;
  });
  const beams = INFRA.map((id, i) => {
    const [x, z] = LOT[id];
    const d = Math.hypot(x, z);
    const from = new Vector3(x, 0.06 + modules[i].model.top + 0.12, z);
    const to = new Vector3((x / d) * 2.4, LAYER_Y - 0.08, (z / d) * 2.4);
    const path = new DotPath(kit, "color-accent-border", "color-accent", 30, 1);
    path.set(new QuadraticBezierCurve3(from, from.clone().lerp(to, 0.5), to));
    world.add(path.dots, ...path.packets);
    return path;
  });

  const deck = new Group();
  deck.position.y = LAYER_Y;
  deck.visible = false;
  const disc = new Mesh(kit.own(new CylinderGeometry(DISC_R, DISC_R, 0.1, 96)), kit.fade("color-fill-1", 0.55, true));
  disc.receiveShadow = true;
  const rim = new Mesh(kit.own(new TorusGeometry(DISC_R, 0.045, 6, 160)), kit.basic("color-accent-border"));
  rim.rotation.x = Math.PI / 2;
  const coreRing = new Mesh(kit.own(new RingGeometry(1.0, 1.08, 64)), kit.basic("color-accent"));
  coreRing.rotation.x = -Math.PI / 2;
  coreRing.position.y = 0.06;
  deck.add(disc, rim, coreRing);
  world.add(deck);

  const n = o.products.length;
  const indexOf = new Map<ProductId, number>(o.products.map((p, i) => [p.id, i]));
  const ringCount = Math.max(1, o.products.filter((p) => p.slot >= 0).length);
  const step = (Math.PI * 2) / ringCount;
  // 环转半格：正前方空出来，两侧对称
  const homes = o.products.map((p) => {
    if (p.slot < 0) return new Vector3(0, LAYER_Y, 0);
    const a = AZ + step / 2 + p.slot * step;
    return new Vector3(Math.cos(a) * RING_R, LAYER_Y, Math.sin(a) * RING_R);
  });
  const big = o.products.map((p) => p.slot < 0);
  // 每个产品脚下一个底座，底座上一束淡淡的光托着图标
  const pods = o.products.map((_, i) => {
    const r = big[i] ? 0.5 : 0.34;
    const lift = big[i] ? CORE_LIFT : ICON_LIFT;
    const pod = new Group();
    pod.position.copy(homes[i]);
    pod.visible = false;
    const base = solid(kit.geo(`socket:${r}`, () => new CylinderGeometry(r, r + 0.04, 0.06, 32)), kit.lambert("color-bg-container"), false);
    base.position.y = 0.08;
    const edge = new Mesh(kit.geo(`socket-edge:${r}`, () => new RingGeometry(r + 0.05, r + 0.1, 40)), kit.basic("color-accent-border"));
    edge.rotation.x = -Math.PI / 2;
    edge.position.y = 0.06;
    const h = lift - 0.15;
    const coneMat = kit.fade("color-accent", 0.1);
    coneMat.side = DoubleSide;
    const cone = new Mesh(kit.geo(`cone:${r}`, () => new CylinderGeometry(r * 1.35, r * 0.85, h, 24, 1, true)), coneMat);
    cone.position.y = 0.11 + h / 2;
    pod.add(base, edge, cone);
    world.add(pod);
    return { pod, coneMat, lift, size: big[i] ? CORE_ICON : ICON };
  });

  // —— 第三幕：用户场景、从产品层流向场景的数据 ——
  const sites = SITES.map((id, i) => {
    const s = buildSite(kit, id);
    s.group.position.set(SITE_X[i], GROUND, SITE_Z);
    s.group.visible = false;
    world.add(s.group);
    return s;
  });
  const flows = SITES.map((id, i) => {
    const x = SITE_X[i];
    const a = Math.atan2(SITE_Z, x);
    const start = new Vector3(Math.cos(a) * (DISC_R - 0.05), LAYER_Y - 0.06, Math.sin(a) * (DISC_R - 0.05));
    const end = new Vector3(x, GROUND + sites[i].top + 0.2, SITE_Z);
    const mid = start.clone().lerp(end, 0.45).add(new Vector3(Math.cos(a) * 1.3, 0.5, Math.sin(a) * 1.3));
    const path = new DotPath(kit, "color-accent-border", "color-accent", 44, 3);
    path.set(new QuadraticBezierCurve3(start, mid, end));
    world.add(path.dots, ...path.packets);
    return { id, start, path, phase: i * 0.29 };
  });

  // —— 空闲：亮起的产品连到它的基础服务、产品、场景；行狼亮起时一圈扫描波扫过平台 ——
  const links = Array.from({ length: MAX_TIES }, () => {
    const path = new DotPath(kit, "color-accent", "chart-7", 48, 2);
    world.add(path.dots, ...path.packets);
    return path;
  });
  const scanMat = kit.fade("color-accent", 0);
  const scan = new Mesh(kit.own(new RingGeometry(0.94, 1, 96)), scanMat);
  scan.rotation.x = -Math.PI / 2;
  scan.position.y = 0.12;
  scan.visible = false;
  world.add(scan);

  const tied = { infra: new Set<InfraId>(), products: new Set<ProductId>(), sites: new Set<SiteId>() };
  let spotNow = -2;
  let inbound = false;
  const setSpot = (spot: number) => {
    if (spot === spotNow) return;
    spotNow = spot;
    tied.infra.clear();
    tied.products.clear();
    tied.sites.clear();
    const p = spot >= 0 ? o.products[spot] : null;
    inbound = Boolean(p?.ties.inbound);
    const targets: Vector3[] = [];
    for (const id of p?.ties.infra ?? []) {
      const i = INFRA.indexOf(id);
      tied.infra.add(id);
      targets.push(new Vector3(LOT[id][0], 0.06 + modules[i].model.top + 0.12, LOT[id][1]));
    }
    for (const id of p?.ties.products ?? []) {
      const i = indexOf.get(id);
      if (i === undefined) continue;
      tied.products.add(id);
      targets.push(homes[i].clone().setY(LAYER_Y + 0.12));
    }
    for (const id of p?.ties.sites ?? []) {
      tied.sites.add(id);
      targets.push(flows[SITES.indexOf(id)].start.clone());
    }
    const from = homes[Math.max(0, spot)].clone().setY(LAYER_Y + 0.12);
    links.forEach((path, j) => {
      const to = targets[j];
      if (!p || !to) {
        path.set(null);
        return;
      }
      const mid = from.clone().lerp(to, 0.5);
      // 产品层上的连线拱起来，不穿过别的图标；往下连基础服务的走直线
      if (to.y > LAYER_Y - 0.5) mid.y += 0.5 + from.distanceTo(to) * 0.12;
      path.set(new QuadraticBezierCurve3(from.clone(), mid, to));
    });
  };

  // —— 相机取景：按画面让出的空间，把整个场景放进剩下的区域 ——
  const framePoints: Vector3[] = [];
  for (const y of [GROUND, 0]) for (const x of [-SIZE / 2, SIZE / 2]) for (const z of [-SIZE / 2, SIZE / 2]) framePoints.push(new Vector3(x, y, z));
  for (let a = 0; a < 16; a++) framePoints.push(new Vector3(Math.cos((a * Math.PI) / 8) * DISC_R, LAYER_Y, Math.sin((a * Math.PI) / 8) * DISC_R));
  pods.forEach((pd, i) => framePoints.push(homes[i].clone().setY(LAYER_Y + pd.lift + pd.size * 0.6 + 0.3)));
  sites.forEach((st, i) => {
    for (let a = 0; a < 8; a++) {
      framePoints.push(new Vector3(SITE_X[i] + Math.cos((a * Math.PI) / 4) * SITE_RADIUS, GROUND, SITE_Z + Math.sin((a * Math.PI) / 4) * SITE_RADIUS));
    }
    framePoints.push(new Vector3(SITE_X[i], GROUND + st.top, SITE_Z));
    // 场景名字写在底座下面，给它留出位置
    framePoints.push(new Vector3(SITE_X[i] + 1.5, GROUND, SITE_Z + 1.5));
  });
  const target = new Vector3(0, 2.6, 0);
  const frame = { left: -10, right: 10, top: 10, bottom: -10 };
  let width = 1;
  let height = 1;
  let unit = 1;
  let insets: Insets = { top: 0, right: 0, bottom: 0, left: 0 };
  /** 亮起的卡片的尺寸，换产品或重新取景时重新量。 */
  let cardFor = -1;
  let cardW = 0;
  let cardH = 0;

  const aim = (az: number) => {
    const dist = 40;
    camera.position.set(
      target.x + Math.cos(EL) * Math.sin(az) * dist,
      target.y + Math.sin(EL) * dist,
      target.z + Math.cos(EL) * Math.cos(az) * dist,
    );
    camera.lookAt(target);
    camera.updateMatrixWorld();
  };

  const fit = () => {
    const rect = o.host.getBoundingClientRect();
    width = Math.max(1, Math.round(rect.width));
    height = Math.max(1, Math.round(rect.height));
    renderer.setSize(width, height, false);
    aim(AZ);
    let minX = Infinity;
    let maxX = -Infinity;
    let minY = Infinity;
    let maxY = -Infinity;
    const v = new Vector3();
    for (const p of framePoints) {
      v.copy(p).applyMatrix4(camera.matrixWorldInverse);
      minX = Math.min(minX, v.x);
      maxX = Math.max(maxX, v.x);
      minY = Math.min(minY, v.y);
      maxY = Math.max(maxY, v.y);
    }
    insets = o.insets();
    const availW = Math.max(40, width - insets.left - insets.right);
    const availH = Math.max(40, height - insets.top - insets.bottom);
    unit = Math.min(availW / (maxX - minX), availH / (maxY - minY), MAX_UNIT);
    const cx = insets.left + availW / 2;
    const cy = insets.top + availH / 2;
    const rx = (minX + maxX) / 2;
    const ry = (minY + maxY) / 2;
    frame.left = rx - cx / unit;
    frame.right = frame.left + width / unit;
    frame.top = ry + cy / unit;
    frame.bottom = frame.top - height / unit;
    Object.assign(camera, frame);
    camera.updateProjectionMatrix();
    // 图标按场景的比例缩放（矢量图，任何大小都清晰）
    o.products.forEach((p, i) => {
      const el = o.labels.get(`icon:${p.id}`);
      if (!el) return;
      const px = `${(pods[i].size * unit).toFixed(1)}px`;
      el.style.width = px;
      el.style.height = px;
    });
    cardFor = -1;
  };

  // —— 每一帧：按时间线摆放（still：减少动态效果或停播时，不加摇摆、跳动） ——
  let lastAct = -1;
  const tmp = new Vector3();
  const anchors = homes.map((h) => h.clone());
  const center = new Vector3(0, LAYER_Y, 0);

  const place = (t: number, still: boolean) => {
    const idle = Math.max(0, t - TL.STORY_END);
    const sway = still ? 0 : Math.sin((idle / 28) * Math.PI * 2) * 0.05;
    // 开场时相机偏右一点，先看清侧面的 HAND INFRA 标牌，讲完时转到正位
    const intro = still ? 0 : 0.16 * (1 - TL.easeInOutCubic(TL.progress(t, 0, TL.STORY_END)));
    aim(AZ + intro + sway);

    const spot = TL.spotlightAt(t, n);
    const level = spot < 0 ? 0 : still ? 1 : TL.spotlightLevel(t);
    const local = TL.spotlightLocal(t);
    setSpot(spot);
    const lit = spot >= 0 ? o.products[spot] : null;

    // 平台、地块、网格、标牌
    platform.group.position.y = -0.4 * (1 - TL.easeOutCubic(TL.progress(t, 0, TL.PLATFORM_RISE)));
    platform.grid.opacity = 0.5 * TL.progress(t, 0.3, 0.6);
    platform.pads.forEach((pad, i) => {
      const s = Math.max(0.001, TL.easeOutBack(TL.progress(t, 0.2 + i * 0.04, 0.4)));
      pad.scale.set(s, 1, s);
    });
    const signLit = TL.progress(t, TL.SIGN_START, TL.SIGN_DUR);
    const sweepAt = t - TL.SIGN_START - TL.SIGN_DUR;
    platform.sign(
      signLit,
      signLit < 1 ? signLit * (platform.signCols + 1) : still ? -9 : frac(sweepAt / 6) * (platform.signCols + 120) - 10,
    );

    // 基础服务一格格搭起来；被亮起的产品连到时浮起一点，地块亮一圈
    modules.forEach(({ model, ring }, i) => {
      const k = TL.progress(t, TL.INFRA_START[i], TL.INFRA_BUILD);
      model.group.visible = k > 0;
      model.reveal(k);
      model.tick(t, still);
      const on = tied.infra.has(INFRA[i]) ? level : 0;
      model.group.position.y = 0.06 + on * 0.12;
      ring.material.opacity = on * 0.85;
    });
    const ck = TL.progress(t, TL.CORE_START, TL.CORE_BUILD);
    core.group.visible = ck > 0;
    core.reveal(ck);
    core.tick(t, still);
    traces.forEach((tr, i) => {
      const k = TL.easeInOutCubic(TL.progress(t, TL.TRACE_START + i * 0.05, TL.TRACE_DUR));
      tr.holder.visible = k > 0;
      tr.strip.scale.x = Math.max(0.001, tr.len * k);
      tr.strip.position.x = (tr.len * k) / 2;
      tr.packet.visible = k >= 1;
      tr.packet.position.set(tr.len * (still ? 0.5 : frac(t * 0.45 + i * 0.13)), 0.04, 0);
    });

    // 第二幕：中心的光柱一直在；各基础服务的光柱讲完后收起，空闲时只看亮起的产品连到谁
    const bk = TL.easeOutCubic(TL.progress(t, TL.BEAM_START, 0.6));
    coreBeam.visible = bk > 0;
    tmp.copy(coreBeamTo).sub(coreBeamFrom);
    coreBeam.scale.set(1, Math.max(0.001, tmp.length() * bk), 1);
    coreBeam.position.copy(coreBeamFrom).addScaledVector(tmp, bk / 2);
    coreBits.forEach((b, j) => {
      const u = still ? 0.2 + j * 0.3 : frac(t * 0.42 + j / 3);
      b.visible = bk >= 1;
      b.position.copy(coreBeamFrom).addScaledVector(tmp, u);
    });
    const fold = 1 - TL.progress(t, TL.STORY_END - 0.6, 0.6);
    beams.forEach((path, i) => {
      const k = TL.easeOutCubic(TL.progress(t, TL.BEAM_START + 0.1 + i * 0.07, 0.6));
      path.draw(k, fold, k >= 1 && !still ? [frac(t * 0.5 + i * 0.17)] : []);
    });

    const lk = TL.easeOutCubic(TL.progress(t, TL.LAYER_START, 0.6));
    deck.visible = lk > 0;
    disc.scale.set(Math.max(0.001, lk), 1, Math.max(0.001, lk));
    rim.scale.setScalar(Math.max(0.001, lk));
    coreRing.scale.setScalar(Math.max(0.001, TL.easeOutBack(TL.progress(t, TL.CORE_PRODUCT_START, 0.5))));

    o.products.forEach((p, i) => {
      const start = big[i] ? TL.CORE_PRODUCT_START : TL.ringStart(p.slot);
      const k = TL.progress(t, start, TL.PRODUCT_RISE);
      const pd = pods[i];
      const ps = TL.easeOutBack(TL.progress(t, start - 0.1, 0.4));
      pd.pod.visible = ps > 0;
      pd.pod.scale.setScalar(Math.max(0.001, ps));
      const on = i === spot ? level : 0;
      pd.coneMat.opacity = 0.1 + 0.22 * on;
      // 图标锚点：H-ZERO 从层面升起，其余从中心飞到自己的位置
      const a = anchors[i];
      if (big[i]) a.copy(homes[i]);
      else a.lerpVectors(center, homes[i], TL.easeOutBack(k));
      const bob = still ? 0 : Math.sin(t * 1.1 + i * 0.7) * 0.05 * TL.progress(t, start + 1, 1);
      // 亮起时浮起一点；H-ZERO 正后方挨着一个图标，只放大不浮起
      a.y = LAYER_Y + pd.lift * (big[i] ? 0.4 + 0.6 * TL.easeOutCubic(k) : 1) + bob + (big[i] ? 0 : on * 0.25);
    });

    // 第三幕：场景一个个搭起来，数据流过去；被亮起的产品服务到的场景，光圈和数据流更亮
    sites.forEach((st, i) => {
      const k = TL.progress(t, TL.SITES_START + i * TL.SITE_STEP, TL.SITE_BUILD);
      st.group.visible = k > 0;
      st.reveal(k);
      st.tick(t, still);
      const served = tied.sites.has(SITES[i]) ? level : 0;
      const pulse = still ? 0.5 : 0.5 + 0.5 * Math.sin(t * 2 + i * 1.3);
      st.halo.material.opacity = k * (0.25 + 0.25 * pulse * TL.progress(t, TL.FLOW_START, 1) + 0.5 * served);
      st.halo.scale.setScalar(1 + 0.1 * served);
    });
    flows.forEach((f, i) => {
      const k = TL.easeInOutCubic(TL.progress(t, TL.FLOW_START + i * 0.12, TL.FLOW_DUR));
      const served = tied.sites.has(f.id) ? level : 0;
      const on = TL.progress(t, TL.FLOW_START + TL.FLOW_DUR * 0.6 + i * 0.12, 0.3) > 0;
      const at = on ? [0, 1, 2].map((j) => (still ? 0.15 + j * 0.3 : frac(t * 0.32 + f.phase + j / 3))) : [];
      f.path.draw(k, 1 + 0.4 * served, at);
    });

    // 空闲：亮起的产品连线（从产品往外画，0.25 秒后开始，0.7 秒画完）
    const reach = TL.easeInOutCubic(TL.clamp01((local - 0.25) / 0.7));
    links.forEach((path, j) => {
      const at = reach >= 1 ? [0, 0.5].map((d) => {
        const u = still ? 0.3 + d : frac(t * 0.55 + j * 0.13 + d);
        return inbound ? 1 - u : u;
      }) : [];
      path.draw(reach, level, at);
    });
    scan.visible = Boolean(lit?.ties.scan) && level > 0;
    if (scan.visible) {
      const u = frac(local / 1.8);
      scan.scale.setScalar(0.6 + u * 7.4);
      scanMat.opacity = level * (1 - u) * 0.65;
    }

    // 当前第几幕：顶部的说明跟着高亮
    const act = TL.actAt(t);
    if (act !== lastAct) {
      lastAct = act;
      o.onAct(act);
    }
    placeOverlay(t, spot, level);
  };

  // —— 叠层：基础服务、场景的名字，产品图标，亮起时的卡片 ——
  const toScreen = (v: Vector3): [number, number] => {
    tmp.copy(v).project(camera);
    return [((tmp.x + 1) / 2) * width, ((1 - tmp.y) / 2) * height];
  };
  const spotState = (on: boolean, level: number) => (level <= 0 ? "" : on ? "lit" : "dim");
  const setState = (el: HTMLElement, state: string) => {
    if ((el.dataset.state ?? "") !== state) el.dataset.state = state;
  };
  const pt = new Vector3();

  const placeOverlay = (t: number, spot: number, level: number) => {
    INFRA.forEach((id, i) => {
      const el = o.labels.get(`infra:${id}`);
      if (!el) return;
      const [x, z] = LOT[id];
      const above = id === TAG_ABOVE;
      if (above) pt.set(x, 0.06 + modules[i].model.top + 0.15, z);
      else pt.set(x + 0.9, 0.06, z + 0.9);
      const [sx, sy] = toScreen(pt);
      el.dataset.place = above ? "above" : "below";
      el.style.transform = `translate3d(${sx.toFixed(1)}px, ${sy.toFixed(1)}px, 0)`;
      const on = tied.infra.has(id);
      el.style.opacity = String(TL.progress(t, TL.INFRA_START[i] + 0.3, 0.4) * (level > 0 && !on ? 1 - 0.55 * level : 1));
      setState(el, spotState(on, level));
    });
    SITES.forEach((id, i) => {
      const el = o.labels.get(`site:${id}`);
      if (!el) return;
      // 底座圆周上离镜头最近的点
      const [sx, sy] = toScreen(pt.set(SITE_X[i] + SITE_RADIUS * Math.SQRT1_2, GROUND, SITE_Z + SITE_RADIUS * Math.SQRT1_2));
      el.style.transform = `translate3d(${sx.toFixed(1)}px, ${sy.toFixed(1)}px, 0)`;
      const on = tied.sites.has(id);
      const shown = TL.progress(t, TL.SITES_START + i * TL.SITE_STEP + 0.4, 0.4);
      el.style.opacity = String(shown * (level > 0 && !on ? 1 - 0.55 * level : 1));
      setState(el, spotState(on, level));
    });
    const [deckX] = toScreen(center);
    o.products.forEach((p, i) => {
      const icon = o.labels.get(`icon:${p.id}`);
      const card = o.labels.get(`card:${p.id}`);
      const start = big[i] ? TL.CORE_PRODUCT_START : TL.ringStart(p.slot);
      const k = TL.progress(t, start, TL.PRODUCT_RISE);
      const on = i === spot ? level : 0;
      const [sx, sy] = toScreen(anchors[i]);
      const scale = (0.3 + 0.7 * TL.easeOutBack(k)) * (1 + (big[i] ? 0.12 : 0.3) * on);
      if (icon) {
        icon.style.transform = `translate3d(${sx.toFixed(1)}px, ${sy.toFixed(1)}px, 0) translate(-50%, -50%) scale(${scale.toFixed(3)})`;
        const near = level > 0 && i !== spot && !tied.products.has(p.id);
        icon.style.opacity = String(Math.min(1, k * 2) * (near ? 1 - 0.5 * level : 1));
        // 离镜头近的压在远的上面，亮起的压在最上面
        icon.style.zIndex = String(Math.round((anchors[i].x + anchors[i].z + 20) * 4) + (on > 0 ? 400 : 0));
      }
      if (!card) return;
      card.style.opacity = String(on);
      if (on <= 0) return;
      if (cardFor !== i) {
        cardFor = i;
        cardW = card.offsetWidth;
        cardH = card.offsetHeight;
      }
      // 卡片放在图标朝外的一侧（H-ZERO 放右侧），放不下就换一侧，再收进画面里
      const half = (pods[i].size * unit * scale) / 2 + CARD_GAP;
      const right = big[i] || sx >= deckX;
      const fitsRight = sx + half + cardW <= width - CARD_EDGE;
      const fitsLeft = sx - half - cardW >= CARD_EDGE;
      const useRight = right ? fitsRight || !fitsLeft : !fitsLeft && fitsRight;
      const left = clamp(useRight ? sx + half : sx - half - cardW, CARD_EDGE, width - CARD_EDGE - cardW);
      const top = clamp(sy - cardH / 2, insets.top, height - CARD_EDGE - cardH);
      card.style.transform = `translate3d(${left.toFixed(1)}px, ${top.toFixed(1)}px, 0)`;
    });
  };

  // —— 播放：讲完之后降到每秒 30 帧左右；连续卡顿先降画质，仍卡就停在讲完后的一帧 ——
  let disposed = false;
  let raf = 0;
  let t = 0;
  let last = 0;
  let slow = 0;
  let quality = 2;
  const render = () => renderer.render(scene, camera);
  const stop = () => {
    cancelAnimationFrame(raf);
    raf = 0;
  };
  const degrade = () => {
    if (quality === 2) {
      quality = 1;
      renderer.setPixelRatio(1);
      renderer.shadowMap.enabled = false;
      scene.traverse((obj) => {
        if (obj instanceof Mesh) for (const m of Array.isArray(obj.material) ? obj.material : [obj.material]) m.needsUpdate = true;
      });
      fit();
      slow = 0;
      return;
    }
    stop();
    t = Math.max(t, TL.STORY_END + TL.SPOT_PERIOD / 2);
    place(t, true);
    render();
  };
  const loop = (now: number) => {
    raf = requestAnimationFrame(loop);
    if (!last) last = now;
    const dt = now - last;
    if (t > TL.STORY_END && dt < 30) return;
    last = now;
    slow = dt > 70 ? slow + 1 : Math.max(0, slow - 1);
    if (slow > 12) {
      degrade();
      if (!raf) return;
    }
    t += Math.min(0.1, dt / 1000);
    place(t, false);
    render();
  };

  const ro = new ResizeObserver(() => {
    if (disposed) return;
    fit();
    place(t, o.reducedMotion || raf === 0);
    render();
  });

  const onLost = (e: Event) => {
    e.preventDefault();
    stop();
    o.onFail();
  };
  o.canvas.addEventListener("webglcontextlost", onLost);

  fit();
  if (o.reducedMotion) t = TL.STORY_END + TL.SPOT_PERIOD / 2;
  place(t, o.reducedMotion);
  render();
  ro.observe(o.host);
  o.onReady();
  if (!o.reducedMotion) raf = requestAnimationFrame(loop);

  return {
    seek(at: number) {
      if (disposed) return;
      stop();
      t = at;
      place(t, false);
      render();
    },
    dispose() {
      disposed = true;
      stop();
      ro.disconnect();
      o.canvas.removeEventListener("webglcontextlost", onLost);
      kit.dispose();
      renderer.dispose();
      renderer.forceContextLoss();
    },
  };
}
