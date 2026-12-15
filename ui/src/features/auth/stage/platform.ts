import { CatmullRomCurve3, Mesh, TubeGeometry, type Group, type Vector3 } from "three";
import { colors as C, group, type Kit, V } from "./kit";
import { progress } from "./timeline";

export function platform(k: Kit, root: Group) {
  const chassis = group(root);
  const layer = (y: number, w: number, d: number, h: number, c: number) => {
    k.panel(chassis, c, 0, y, 0, w, d, h, 0.96).rotation.x = -Math.PI / 2;
  };
  layer(-0.755, 11.91, 6.14, 0.25, C.dark);
  layer(-0.582, 12.1, 6.33, 0.074, C.coral);
  layer(-0.396, 12.38, 6.61, 0.234, C.night);
  layer(-0.191, 12.44, 6.67, 0.074, C.teal);
  layer(-0.074, 12.53, 6.76, 0.091, C.ivory);
  for (const side of [-1, 1]) {
    for (let i = 0; i < 10; i++) k.box(chassis, C.silver, side * (4.74 - i * 0.21), -0.384, 3.345, 0.09, 0.068, 0.022, 0.01);
    for (const z of [-2.74, 2.74]) {
      k.drum(chassis, C.silver, side * 5.44, 0.024, z, 0.125, 0.038);
      k.box(chassis, C.night, side * 5.44, 0.05, z, 0.145, 0.025, 0.04, 0.005);
    }
  }
  k.box(chassis, C.teal, 0, -0.383, 3.325, 3.68, 0.27, 0.072);
  for (let i = -4; i <= 4; i++) k.box(chassis, C.gold, i * 0.383, -0.38, 3.378, 0.25, 0.064, 0.027, 0.011);
  k.fuse(chassis);
  k.shadow(root, 0, -0.91, 0, 17.7, 10.2, 0.64);
  k.shadow(root, 0, -0.899, 0, 14.98, 8.38, 0.77);
  k.shadow(root, 0.72, -0.93, -0.4, 16.9, 10.7, 0.36);
}

export function cable(k: Kit, root: Group, points: Vector3[], start: number, finish: number) {
  const curve = new CatmullRomCurve3(points);
  const line = new Mesh(k.own(new TubeGeometry(curve, 40, 0.056, 8)), k.paint(C.silver));
  root.add(line);
  const light = new Mesh(k.own(new TubeGeometry(curve, 40, 0.064, 8)), k.paint(C.teal));
  root.add(light);
  const spark = k.ball(root, k.paint(C.gold, true), 0, 0, 0, 0.114);
  const total = light.geometry.index!.count;
  return (t: number) => {
    const v = progress(t, start, finish);
    light.geometry.setDrawRange(0, Math.floor((v * total) / 3) * 3);
    spark.visible = t > start;
    if (spark.visible) spark.position.copy(curve.getPointAt(t < finish ? v : ((t - finish) * 0.625) % 1));
  };
}

export function station(k: Kit, parent: Group, x: number, z: number) {
  const obj = group(parent, x, 0, z);
  k.shadow(obj, 0, 0.016, 0, 1.9, 1.75);
  k.drum(obj, C.dark, 0, 0.136, 0, 0.579, 0.248, 0.513);
  k.drum(obj, C.silver, 0, 0.708, 0, 0.312, 1.09, 0.246);
  k.drum(obj, C.dark, 0, 1.25, 0, 0.475, 0.135, 0.51);
  k.box(obj, C.ivory, 0, 1.394, 0, 1.31, 0.209, 1.056, 0.1);
  k.drum(obj, C.dark, 0, 1.519, 0, 0.385, 0.078);
  k.fuse(obj);
  const b = k.drum(obj, C.coral, 0, 1.608, 0, 0.317, 0.124);
  return (pressure: number, ok: boolean) => {
    b.position.y = 1.61 - 0.078 * pressure;
    b.material = k.paint(ok ? C.green : C.coral);
  };
}

export function foliage(k: Kit, root: Group, x: number, z: number) {
  const pot = group(root, x, 0, z);
  k.shadow(pot, 0, 0.02, 0, 1.63, 1.44);
  k.drum(pot, C.rust, 0, 0.308, 0, 0.322, 0.6, 0.445);
  k.drum(pot, C.peach, 0, 0.625, 0, 0.47, 0.105);
  k.drum(pot, C.sole, 0, 0.68, 0, 0.405, 0.025);
  for (let i = 0; i < 7; i++) {
    const a = i * 2.398;
    const branch = group(pot, 0, 0.63, 0);
    branch.rotation.y = a;
    branch.rotation.z = 0.17 + i * 0.128;
    k.ball(branch, i % 2 ? 0x378274 : 0x5aab8c, 0, 0.555, 0, 0.183, 0.49 + (7 - i) * 0.051, 0.11);
    k.rod(branch, C.teal, V(0, 0, 0), V(0, 0.78, 0.077), 0.018);
  }
  k.fuse(pot);
}
