// 日志的颜色。程序输出的 16 色按底色调过，都不低于 4.5:1（ansi.test.tsx 逐个核对）；浅色、深色各一套。
// 底色 paper 与 globals.css 的 --muted（浅色）、--background（深色）一致，改那里要同步改这里。
export const logColors = {
  light: {
    text: "#2a2622", light: "#fcfbf9", paper: "#f6f4f1", fill: "#e4e0d8", card: "#fefefd",
    base: [
      "#1f1e1c", "#b3222b", "#296e38", "#855605", "#255d96", "#8a3d7a", "#17726d", "#51504a",
      "#6b6961", "#c02c33", "#2a753b", "#8a6100", "#2d6cb0", "#a5488f", "#1a7772", "#1f1e1c",
    ],
  },
  dark: {
    text: "#e9e6e1", light: "#f7f5f0", paper: "#211f1e", fill: "#cfcbc2", card: "#f2efe9",
    base: [
      "#a29e96", "#f0908a", "#86c48b", "#d9ae5c", "#8bb8e8", "#d59ac8", "#75c4bd", "#dedad2",
      "#b5b1a8", "#f6a6a0", "#9ad69f", "#e8c37a", "#a4caf2", "#e3b2d8", "#8fd6cf", "#f7f5f0",
    ],
  },
} as const;
