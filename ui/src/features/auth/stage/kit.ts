import type { BufferGeometry, Material, Object3D } from "three";
import {
  BoxGeometry,
  CanvasTexture,
  Color,
  CylinderGeometry,
  DoubleSide,
  ExtrudeGeometry,
  Group,
  Mesh,
  MeshBasicMaterial,
  MeshPhongMaterial,
  PlaneGeometry,
  Shape,
  SphereGeometry,
  SRGBColorSpace,
  TorusGeometry,
  Vector3,
} from "three";
import { RoundedBoxGeometry } from "three/addons/geometries/RoundedBoxGeometry.js";
import { mergeGeometries } from "three/addons/utils/BufferGeometryUtils.js";
import { tokens } from "@/design/tokens";

export const colors = {
  ivory: 0xfff9ef,
  white: 0xffffff,
  paper: 0xf3f0e8,
  silver: 0xb5c8c9,
  teal: 0x146570,
  dark: 0x193747,
  night: 0x102836,
  ink: 0x183240,
  coral: 0xe66540,
  rust: 0xb94327,
  peach: 0xffb486,
  gold: 0xffb54e,
  mint: 0x49e3af,
  green: 0x06836e,
  aqua: 0x68d5e0,
  blue: 0x2578cd,
  hair: 0x302736,
  skin: 0xf4af83,
  blush: 0xeb8769,
  sole: 0x4b494a,
};
export const V = (x: number, y: number, z: number) => new Vector3(x, y, z);
export function group(parent: Object3D, x = 0, y = 0, z = 0) {
  const g = new Group();
  g.position.set(x, y, z);
  parent.add(g);
  return g;
}

export function surface(w: number, h: number) {
  const el = document.createElement("canvas");
  el.width = w;
  el.height = h;
  const ctx = el.getContext("2d");
  if (!ctx) throw new Error("Canvas2D");
  return ctx;
}
export function css(c: number) {
  return new Color(c).getStyle();
}
export function text(
  g: CanvasRenderingContext2D,
  str: string,
  x: number,
  y: number,
  size: number,
  c: number,
  weight = 600,
  align: CanvasTextAlign = "center",
) {
  g.fillStyle = css(c);
  g.font = weight + " " + size + "px " + tokens["font-family"];
  g.textAlign = align;
  g.textBaseline = "middle";
  g.fillText(str, x, y);
}
export function fill(g: CanvasRenderingContext2D, c: number, x: number, y: number, w: number, h: number, r: number) {
  g.fillStyle = css(c);
  g.beginPath();
  g.roundRect(x, y, w, h, r);
  g.fill();
}

export function createKit() {
  const resources = new Set<{ dispose(): void }>();
  const geo = new Map<string, BufferGeometry>();
  const mats = new Map<string, Material>();
  const own = <T extends { dispose(): void }>(x: T) => {
    resources.add(x);
    return x;
  };
  function shape(key: string, factory: () => BufferGeometry) {
    if (!geo.has(key)) geo.set(key, own(factory()));
    return geo.get(key)!;
  }
  function paint(c: number, unlit = false) {
    const id = (unlit ? "light" : "lit") + c;
    if (!mats.has(id))
      mats.set(
        id,
        own(
          unlit ? new MeshBasicMaterial({ color: c }) : new MeshPhongMaterial({ color: c, shininess: 38, specular: 0x242124 }),
        ),
      );
    return mats.get(id)!;
  }
  function piece(parent: Object3D, geometry: BufferGeometry, c: number | Material, x: number, y: number, z: number) {
    const m = new Mesh(geometry, typeof c === "number" ? paint(c) : c);
    m.position.set(x, y, z);
    parent.add(m);
    return m;
  }
  function box(
    parent: Object3D,
    c: number | Material,
    x: number,
    y: number,
    z: number,
    w: number,
    h: number,
    d: number,
    r = 0.04,
  ) {
    const b = shape([w, h, d, r].join("/"), () => (r ? new RoundedBoxGeometry(w, h, d, 1, r) : new BoxGeometry(w, h, d)));
    return piece(parent, b, c, x, y, z);
  }
  function ball(parent: Object3D, c: number | Material, x: number, y: number, z: number, w: number, h = w, d = w) {
    const m = piece(
      parent,
      shape("sphere", () => new SphereGeometry(1, 24, 16)),
      c,
      x,
      y,
      z,
    );
    m.scale.set(w, h, d);
    return m;
  }
  function drum(
    parent: Object3D,
    c: number | Material,
    x: number,
    y: number,
    z: number,
    radius: number,
    height: number,
    top = radius,
  ) {
    return piece(
      parent,
      shape("drum" + [radius, height, top].join("/"), () => new CylinderGeometry(top, radius, height, 36)),
      c,
      x,
      y,
      z,
    );
  }
  function hoop(parent: Object3D, c: number | Material, x: number, y: number, z: number, radius: number, tube: number) {
    return piece(
      parent,
      shape("hoop" + [radius, tube].join("/"), () => new TorusGeometry(radius, tube, 8, 40)),
      c,
      x,
      y,
      z,
    );
  }
  function rod(parent: Object3D, c: number | Material, a: Vector3, b: Vector3, r: number) {
    const m = drum(parent, c, 0, 0, 0, r, 1);
    align(m, a, b);
    return m;
  }
  function panel(parent: Object3D, c: number, x: number, y: number, z: number, w: number, h: number, d: number, r: number) {
    const key = "panel" + [w, h, d, r].join("/");
    const rounded = shape(key, () => {
      const f = new Shape();
      const a = w / 2,
        b = h / 2;
      f.moveTo(-a + r, -b);
      f.lineTo(a - r, -b);
      f.quadraticCurveTo(a, -b, a, -b + r);
      f.lineTo(a, b - r);
      f.quadraticCurveTo(a, b, a - r, b);
      f.lineTo(-a + r, b);
      f.quadraticCurveTo(-a, b, -a, b - r);
      f.lineTo(-a, -b + r);
      f.quadraticCurveTo(-a, -b, -a + r, -b);
      const edge = Math.min(0.035, d / 4);
      return new ExtrudeGeometry(f, {
        depth: d,
        bevelSize: edge,
        bevelThickness: edge,
        curveSegments: 6,
        bevelSegments: 2,
      }).translate(0, 0, -d / 2);
    });
    return piece(parent, rounded, c, x, y, z);
  }
  function texture(ctx: CanvasRenderingContext2D) {
    const t = own(new CanvasTexture(ctx.canvas));
    t.colorSpace = SRGBColorSpace;
    t.anisotropy = 4;
    return t;
  }
  function decal(parent: Object3D, ctx: CanvasRenderingContext2D, x: number, y: number, z: number, w: number, h: number) {
    const material = own(new MeshBasicMaterial({ map: texture(ctx), transparent: true, depthWrite: false, side: DoubleSide }));
    const m = piece(
      parent,
      shape("quad", () => new PlaneGeometry(1, 1)),
      material,
      x,
      y,
      z,
    );
    m.scale.set(w, h, 1);
    return { m, material };
  }
  const g = surface(96, 96);
  const grad = g.createRadialGradient(48, 48, 0, 48, 48, 48);
  grad.addColorStop(0, "rgba(23,39,44,.46)");
  grad.addColorStop(0.55, "rgba(29,43,45,.22)");
  grad.addColorStop(1, "rgba(45,46,50,0)");
  g.fillStyle = grad;
  g.fillRect(0, 0, 96, 96);
  const shade = texture(g);
  function shadow(parent: Object3D, x: number, y: number, z: number, w: number, d: number, opacity = 1) {
    const mat = own(new MeshBasicMaterial({ map: shade, transparent: true, opacity, depthWrite: false }));
    const m = piece(
      parent,
      shape("quad", () => new PlaneGeometry(1, 1)),
      mat,
      x,
      y,
      z,
    );
    m.scale.set(w, d, 1);
    m.rotation.x = -Math.PI / 2;
    m.renderOrder = -2;
    return m;
  }
  // 合并局部刚性零件，保留关节、灯带、屏幕和可动部件的独立变换。
  function fuse(parent: Group) {
    const list = parent.children.filter(
      (m): m is Mesh<BufferGeometry, MeshPhongMaterial> =>
        m instanceof Mesh && m.material instanceof MeshPhongMaterial && !m.material.transparent,
    );
    if (list.length < 2) return;
    const parts = list.map((m) => {
      m.updateMatrix();
      const b = m.geometry.index ? m.geometry.toNonIndexed() : m.geometry.clone();
      b.applyMatrix4(m.matrix);
      const a = b.getAttribute("position").clone();
      const { r, g, b: blue } = m.material.color;
      for (let i = 0; i < a.count; i++) a.setXYZ(i, r, g, blue);
      b.setAttribute("color", a);
      parent.remove(m);
      return b;
    });
    const joined = mergeGeometries(parts);
    if (!joined) throw new Error("Invalid geometry");
    parts.forEach((b) => b.dispose());
    piece(parent, own(joined), own(new MeshPhongMaterial({ vertexColors: true, shininess: 42, specular: 0x222021 })), 0, 0, 0);
  }
  return {
    own,
    paint,
    box,
    ball,
    drum,
    hoop,
    rod,
    panel,
    texture,
    decal,
    shadow,
    fuse,
    dispose() {
      for (const item of resources) item.dispose();
      resources.clear();
      geo.clear();
      mats.clear();
    },
  };
}
export type Kit = ReturnType<typeof createKit>;
export function align(m: Mesh, a: Vector3, b: Vector3) {
  const delta = b.clone().sub(a);
  m.position.lerpVectors(a, b, 0.5);
  m.scale.y = delta.length();
  m.quaternion.setFromUnitVectors(V(0, 1, 0), delta.normalize());
}
