import { useEffect, useState } from "react";
import { Button, Col, Row } from "antd";
import { msg } from "@/i18n";
import { VersionSelect } from "../versions/VersionControls";
import { hasRevision, useVersions, validVersion } from "../versions/requests";
import V from "../versions/messages.json";
import { MemberPicker } from "./MemberPicker";
import type { DraftMember } from "./draft";
import M from "./messages.json";
import s from "./memberTemplates.module.css";
import { ErrorState, Field, Notice } from "@/foundation";

type Props = { env: string; member: DraftMember; onChange: (value: DraftMember) => void };
const T = msg.apps.templates;

/** 运行组成员的模板和版本：一行两个字段，左边是所选模板和“更换模板”，右边是版本下拉。 */
export function MemberTemplate({ env, member, onChange }: Props) {
  const [open, setOpen] = useState(false);
  const list = useVersions(env, member.templateId);
  const current = list.data?.currentVersion;
  const version = member.templateVersion;
  const chosen = list.data?.items.find(v => v.version === version);
  const unavailable = !!version && (list.isError || list.isFetching || !chosen || chosen.revision !== member.revision);
  useEffect(() => {
    // 仅新成员首次使用版本表的当前版本，编辑已有选择不走默认值。
    if (version === undefined && !list.isFetching && list.isSuccess && typeof current === "string" && validVersion(current) &&
        hasRevision(list.data.revision)) {
      onChange({ ...member, templateVersion: current, revision: list.data.revision });
    } else if (unavailable !== !!member.unavailable) {
      onChange({ ...member, unavailable });
    }
  }, [current, version, member, list.isFetching, list.isSuccess, list.data, onChange, unavailable]);

  return <>
    <Row gutter={[24, 16]}>
      <Col span={12}>
        <Field label={T.groupMemberTemplate}>
          <div className={s.binding}>
            {member.label && <span className={s.name} title={member.label}>{member.label}</span>}
            <Button onClick={() => setOpen(true)}>{member.templateId ? M.change : M.choose}</Button>
          </div>
        </Field>
      </Col>
      <Col span={12}>
        <Field label={T.groupMemberVersion} help={V.groupRule}>
          <VersionSelect block list={list} label={V.member + " " + member.key} version={version}
            onChange={value => onChange({ ...member, templateVersion: value,
              revision: list.data?.items.find(v => v.version === value)?.revision })} />
        </Field>
      </Col>
    </Row>
    {list.error && <ErrorState error={list.error} onRetry={() => void list.refetch()} />}
    {list.isSuccess && !list.isFetching && (!list.data.items.length ||
      (version && chosen?.revision !== member.revision)) && <Notice>{M.changed}</Notice>}
    {open && <MemberPicker env={env} member={member} cancel={() => setOpen(false)}
      confirm={row => {
        onChange({ ...member, templateId: row.id, templateVersion: row.version, revision: row.revision, label: row.name, unavailable: false });
        setOpen(false);
      }} />}
  </>;
}
