// 组件总览页（/console/components，对照 DESIGN.md 第 4、5 节与 18-components.png）。
import React, { useState } from "react";
import {
  Alert,
  Button,
  CardHead,
  Checkbox,
  ChipSelect,
  CodeViewer,
  ConfirmDanger,
  CopyText,
  DagGraph,
  DataTable,
  Descriptions,
  DiffViewer,
  Drawer,
  EnvTag,
  FormField,
  Input,
  KeyValueStrip,
  LogViewer,
  Modal,
  OptionCards,
  PageCard,
  SegmentBar,
  Segmented,
  Select,
  StageBar,
  StatTile,
  StatusDot,
  StatusTag,
  StepTree,
  Steps,
  Switch,
  Tabs,
  Tag,
  useToast,
} from "../components";

export default function ComponentsShowcase() {
  const toast = useToast();
  const [tab, setTab] = useState("controls");
  const [seg, setSeg] = useState("yaml");
  const [cardVal, setCardVal] = useState("deploy");
  const [chips, setChips] = useState(["auth-svc", "order-api"]);
  const [sw, setSw] = useState(true);
  const [chk, setChk] = useState(true);
  const [modalOpen, setModalOpen] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [dangerOpen, setDangerOpen] = useState(false);
  const [stepKey, setStepKey] = useState("deploy-m2");

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "controls", label: "按钮与表单" },
          { key: "status", label: "状态与进度" },
          { key: "data", label: "表格与反馈" },
          { key: "code", label: "代码、日志与编排图" },
        ]}
      />
      <div className="scroll fill card-pad">
        {tab === "controls" ? (
          <div className="col" style={{ gap: 24 }}>
            <div>
              <h2 className="card-title" style={{ marginBottom: 12 }}>按钮层级</h2>
              <div style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
                <Button variant="primary" icon="plus" onClick={() => toast.success("主操作已触发")}>主按钮</Button>
                <Button>默认按钮</Button>
                <Button variant="danger" onClick={() => setDangerOpen(true)}>L3 危险确认</Button>
                <Button variant="danger-outline">危险描边</Button>
                <Button variant="text">文字按钮</Button>
                <Button variant="link">链接按钮</Button>
                <Button disabled>禁用按钮</Button>
                <Button loading>提交中</Button>
              </div>
            </div>

            <div>
              <h2 className="card-title" style={{ marginBottom: 12 }}>选项卡片与选择标签</h2>
              <div className="form">
                <FormField label="交付场景" required>
                  <OptionCards
                    value={cardVal}
                    onChange={setCardVal}
                    options={[
                      { value: "deploy", label: "全量部署", desc: "基于齐套制品，按向导完成新站点全量部署" },
                      { value: "upgrade", label: "补丁升级", desc: "只升级相对现网台账发生变化的服务" },
                      { value: "scaleOut", label: "规格扩容", desc: "调整实例数和资源规格" },
                    ]}
                  />
                </FormField>
                <FormField label="目标服务（多选）">
                  <ChipSelect
                    values={chips}
                    onChange={setChips}
                    options={[
                      { value: "db-init", label: "db-init (M1)" },
                      { value: "auth-svc", label: "auth-svc (M2)" },
                      { value: "order-api", label: "order-api (M3)" },
                      { value: "gateway-k8s", label: "gateway-k8s (K8s)" },
                    ]}
                  />
                </FormField>
                <div style={{ display: "flex", gap: 16, alignItems: "center", flexWrap: "wrap", marginTop: 16 }}>
                  <Segmented value={seg} onChange={setSeg} options={[{ value: "yaml", label: "YAML" }, { value: "json", label: "JSON" }]} />
                  <Switch checked={sw} onChange={setSw} label="受保护目标开启变更门控" />
                  <Checkbox checked={chk} onChange={setChk} label="自动核对 SHA-256 摘要" />
                </div>
                <div style={{ display: "flex", gap: 8, marginTop: 16 }}>
                  <Button onClick={() => setModalOpen(true)}>打开对话框</Button>
                  <Button onClick={() => setDrawerOpen(true)}>打开抽屉</Button>
                </div>
              </div>
            </div>
          </div>
        ) : null}

        {tab === "status" ? (
          <div className="col" style={{ gap: 24 }}>
            <div className="stats">
              <StatTile label="进行中工程" value={3} unit="个" sub="覆盖 2 个产品版本" />
              <StatTile label="待我审批" value={4} unit="项" sub="高危操作 2 · 变更 2" tone="warning" />
              <StatTile label="近 7 天失败作业" value={1} unit="次" sub="点击查看详情" tone="error" />
              <StatTile label="在线节点" value={12} unit="/ 12" sub="Go Agent 10 · Salt 2" />
            </div>

            <div>
              <h2 className="card-title" style={{ marginBottom: 12 }}>状态点与状态标签（颜色 + 形状双编码）</h2>
              <div style={{ display: "flex", flexWrap: "wrap", gap: 16, marginBottom: 12 }}>
                <StatusDot status="succeeded" />
                <StatusDot status="running" />
                <StatusDot status="unconfirmed" />
                <StatusDot status="failed" />
                <StatusDot status="manual_intervention" />
                <StatusDot status="skipped" />
              </div>
              <div style={{ display: "flex", flexWrap: "wrap", gap: 8 }}>
                <EnvTag envClass="production" />
                <EnvTag envClass="staging" />
                <EnvTag envClass="development" />
                <EnvTag envClass="custom" />
                <StatusTag status="accepted" />
                <StatusTag status="pending_approval" />
                <StatusTag status="failed" />
                <Tag>中性标签</Tag>
              </div>
            </div>

            <div>
              <h2 className="card-title" style={{ marginBottom: 12 }}>阶段条、分段进度条与步骤树</h2>
              <div className="col" style={{ gap: 16 }}>
                <StageBar total={4} completed={2} currentLabel="部署与调测 · M2" />
                <SegmentBar ok={8} run={2} warn={1} err={1} total={14} />
                <Steps current={1} items={[{ title: "提交" }, { title: "审批" }, { title: "分批执行" }, { title: "验收" }]} />
                <div className="card" style={{ maxWidth: 320 }}>
                  <StepTree
                    activeKey={stepKey}
                    onSelect={(n) => setStepKey(n.key)}
                    nodes={[
                      { key: "scene", title: "场景确认", status: "done" },
                      {
                        key: "prepare",
                        title: "部署前准备",
                        status: "done",
                        children: [
                          { key: "precheck", title: "部署前检查", status: "done" },
                        ],
                      },
                      {
                        key: "deploy",
                        title: "部署与调测",
                        status: "running",
                        children: [
                          { key: "deploy-m1", title: "M1 服务部署", status: "done" },
                          { key: "deploy-m2", title: "M2 服务部署", status: "running" },
                          { key: "deploy-m3", title: "M3 服务部署", status: "todo" },
                        ],
                      },
                      { key: "accept", title: "验收", status: "todo" },
                    ]}
                  />
                </div>
              </div>
            </div>
          </div>
        ) : null}

        {tab === "data" ? (
          <div className="col" style={{ gap: 20 }}>
            <Alert tone="info" title="信息提示条">说明当前步骤的数据来源与校验门控。</Alert>
            <Alert tone="warning" title="警告提示条">存在待核对或未审批项，处理前不可放行。</Alert>
            <Alert tone="error" title="错误提示条">目标节点心跳超时，请先巡检执行通道。</Alert>
            <KeyValueStrip
              items={[
                { label: "执行方式", value: "逐个执行，失败即停" },
                { label: "产品版本", value: "sample-erp 1.1.0", mono: true },
                { label: "计划摘要", value: <CopyText text="sha256:9f2c8d1b4410e41b" truncate /> },
                { label: "通道策略", value: "按主机自动选择" },
              ]}
            />
            <Descriptions
              items={[
                { label: "环境名称", value: "华东生产" },
                { label: "环境标识", value: "main", mono: true },
                { label: "受保护目标", value: "production" },
                { label: "审计保留", value: "180 天" },
              ]}
            />
            <div className="card stack">
              <CardHead title="示例数据表" />
              <DataTable
                compact
                rows={[
                  { id: "1", name: "auth-svc", version: "1.1.0", status: "succeeded" },
                  { id: "2", name: "order-api", version: "1.1.0", status: "running" },
                  { id: "3", name: "gateway-k8s", version: "1.0.0", status: "unconfirmed" },
                ]}
                columns={[
                  { key: "name", title: "服务名称", render: (r) => <span className="name">{r.name}</span> },
                  { key: "version", title: "版本", mono: true },
                  { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
                ]}
              />
            </div>
          </div>
        ) : null}

        {tab === "code" ? (
          <div className="col" style={{ gap: 16 }}>
            <CodeViewer language="yaml" code={"apiVersion: hiops/v2\nproduct: sample-erp\nversion: 1.1.0\nservices:\n  - name: auth-svc\n    tier: M2\n"} />
            <DiffViewer title="版本配置差异（1.0.0 → 1.1.0）" before={"replicas: 2\nmemory: 512Mi\n"} after={"replicas: 4\nmemory: 1Gi\n"} />
            <div className="card stack" style={{ height: 220 }}>
              <LogViewer lines={["[14:32:01] 开始执行步骤 auth-svc", "[14:32:04] WARN 端口检测重试 1/3", "[14:32:06] 执行成功，退出码 0"]} />
            </div>
            <div className="card stack" style={{ height: 280 }}>
              <DagGraph
                columns={[
                  { id: "m1", name: "数据层", version: "1.1.0", nodes: [{ id: "db-init", name: "db-init", kind: "sqlTool", status: "succeeded" }] },
                  { id: "m2", name: "核心服务", version: "1.1.0", nodes: [{ id: "auth-svc", name: "auth-svc", kind: "script", status: "running", after: ["db-init"] }] },
                  { id: "m3", name: "网关层", version: "1.1.0", nodes: [{ id: "gateway-k8s", name: "gateway-k8s", kind: "containerDeploy", status: "pending", after: ["auth-svc"] }] },
                ]}
                edges={[{ from: "db-init", to: "auth-svc" }, { from: "auth-svc", to: "gateway-k8s" }]}
              />
            </div>
          </div>
        ) : null}
      </div>

      <Modal open={modalOpen} title="标准对话框" onClose={() => setModalOpen(false)} footer={<Button variant="primary" onClick={() => setModalOpen(false)}>确定</Button>}>
        <FormField label="示例输入"><Input placeholder="输入内容" /></FormField>
        <FormField label="部署目标"><Select options={[{ value: "staging", label: "staging" }, { value: "production", label: "production（需审批）" }]} /></FormField>
      </Modal>
      <Drawer open={drawerOpen} title="编辑对象 · 华东生产" onClose={() => setDrawerOpen(false)} footer={<><Button onClick={() => setDrawerOpen(false)}>取消</Button><Button variant="primary" onClick={() => setDrawerOpen(false)}>保存</Button></>}>
        <p className="muted">抽屉页脚固定操作按钮，表单主体可独立滚动。</p>
      </Drawer>
      <ConfirmDanger
        open={dangerOpen}
        title="删除环境“研发联调”"
        productionEnvName="华东生产"
        description="删除后不可恢复，关联的受管文件、审计索引及任务记录将被永久清理。"
        confirmText="研发联调"
        onClose={() => setDangerOpen(false)}
        onConfirm={() => {
          setDangerOpen(false);
          toast.success("已触发 L3 确认示例");
        }}
      />
    </PageCard>
  );
}
