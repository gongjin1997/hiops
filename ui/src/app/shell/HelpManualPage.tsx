// 本地导航使用手册（DESIGN.md 3.2、5.20）：从帮助菜单“使用手册”在新标签页打开，仅提供外壳与导航说明。
import { Typography } from "antd";
import { msg } from "@/i18n";
import { Panel, SectionTitle } from "@/foundation";
import s from "./shell.module.css";

const M = msg.shell.manual;

export function HelpManualPage() {
  return (
    <Panel>
      <p className="hi-muted">{M.intro}</p>
      {M.sections.map((sec) => (
        <section key={sec.title} className={s.manualSection}>
          <SectionTitle>{sec.title}</SectionTitle>
          <ul className={s.manualList}>
            {sec.items.map((item) => (
              <li key={item}>{item}</li>
            ))}
          </ul>
        </section>
      ))}
      <section className={s.manualSection}>
        <SectionTitle>{M.shortcutsTitle}</SectionTitle>
        <table className={s.shortcutTable}>
          <tbody>
            {msg.shell.shortcuts.items.map(([k, v]) => (
              <tr key={k}>
                <td><Typography.Text keyboard>{k}</Typography.Text></td>
                <td>{v}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
    </Panel>
  );
}
