import { msg } from "@/i18n";
import { tokens } from "@/design/tokens";
import { colors as C, css, fill, surface, text } from "./kit";
import { dotText } from "./wordmark";
import logo from "./products/huilianyi.svg?raw";

const T = msg.auth.stage;
const letters = dotText("HAND INFRA");
export async function brandAsset() {
  const image = new Image();
  image.src =
    "data:image/svg+xml;charset=utf-8," + encodeURIComponent(logo.replace("<svg ", '<svg width="1470" height="182" '));
  await image.decode();
  return image;
}

export function backdrop() {
  const g = surface(1080, 960);
  g.fillStyle = tokens["color-bg-layout"];
  g.fillRect(0, 0, 1080, 960);
  const light = g.createRadialGradient(558, 494, 20, 540, 480, 475);
  light.addColorStop(0, "rgba(255,250,242,1)");
  light.addColorStop(0.64, "rgba(249,237,213,.56)");
  light.addColorStop(1, "rgba(245,244,239,0)");
  g.fillStyle = light;
  g.fillRect(0, 0, 1080, 960);
  return g;
}

export function headings(g: CanvasRenderingContext2D, phase: number) {
  const act = Math.min(phase, 2);
  g.clearRect(0, 0, 1080, 210);
  for (const p of letters.dots) {
    g.fillStyle = p.on ? tokens["color-brand-dark"] : tokens["color-fill-3"];
    g.fillRect(58 + p.col * 5, 44 + p.row * 5, 4, 4);
  }
  text(g, T.titles[phase], 56, 145, 49, C.ink, 700, "left");
  text(g, T.chapters[act], 1021, 65, 25, C.teal, 600, "right");
  for (let i = 0; i < 3; i++) fill(g, i === act ? C.coral : C.silver, 858 + i * 57, 135, 49, 7, 3.5);
}

export function label(str: string, fg = C.ivory, bg = C.night) {
  const g = surface(448, 100);
  fill(g, bg, 0, 0, 448, 100, 22);
  text(g, str, 224, 52, 61, fg);
  return g;
}
export function logoPanel(image: HTMLImageElement) {
  const g = surface(896, 240);
  fill(g, C.white, 0, 0, 896, 240, 29);
  g.drawImage(image, 59, 72, 778, 96);
  return g;
}

function check(g: CanvasRenderingContext2D, x: number, y: number, r: number) {
  fill(g, C.green, x - r, y - r, r * 2, r * 2, r);
  g.beginPath();
  g.strokeStyle = css(C.white);
  g.lineCap = "round";
  g.lineJoin = "round";
  g.lineWidth = 0.2 * r;
  g.moveTo(x - 0.46 * r, y);
  g.lineTo(x - 0.1 * r, y + 0.33 * r);
  g.lineTo(x + 0.49 * r, y - 0.36 * r);
  g.stroke();
}

export function ticket(state: number) {
  const g = surface(840, 520);
  const accent = state === 2 || state === 3 ? C.green : C.coral;
  fill(g, C.white, 0, 0, 840, 520, 47);
  fill(g, accent, 0, 0, 840, 130, 43);
  fill(g, accent, 0, 71, 840, 59, 0);
  text(g, T.trip, 51, 66, 58, C.white, 700, "left");
  text(g, T.id, 783, 66, 51, C.white, 600, "right");
  text(g, T.origin, 149, 220, 79, C.ink, 700);
  text(g, T.destination, 681, 220, 79, C.ink, 700);
  fill(g, C.silver, 293, 216, 242, 7, 4);
  fill(g, accent, 275, 201, 36, 36, 18);
  fill(g, accent, 518, 201, 36, 36, 18);
  g.strokeStyle = css(C.silver);
  g.lineWidth = 3;
  g.setLineDash([11, 11]);
  g.beginPath();
  g.moveTo(0, 308);
  g.lineTo(840, 308);
  g.stroke();
  g.setLineDash([]);
  if (state !== 3) text(g, T.date, 193, 410, 45, C.ink);
  else {
    check(g, 87, 411, 42);
    text(g, T.approved, 246, 411, 58, C.green, 700);
  }
  fill(g, state === 0 ? C.coral : state === 1 || state === 4 ? C.teal : C.green, 392, 346, 401, 127, 30);
  text(g, [T.submit, T.approve, T.approved, T.book, T.review][state], 591, 412, 58, C.white, 700);
  return g;
}
export function eventTag() {
  const g = surface(438, 166);
  fill(g, C.white, 0, 0, 438, 166, 24);
  check(g, 77, 83, 50);
  text(g, T.id, 279, 84, 61, C.ink, 700);
  return g;
}
