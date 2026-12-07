# 原 XAC Runtime 登记

平台启动通过 `LIVEOPS_APPDEPLOY_XAC_PROVIDERS` 读取 JSON 对象。每个属性名是本地平台环境 ID，值分别登记该环境的 HTTPS Runtime。无登记的环境不调用 XAC。通过 `scripts/local` 启动时，可在受控的本地配置中设置同名变量。

以下为隔离站点登记示例。站点、选路键、站点授权令牌和模板摘要均应使用已授权的登记值。

```json
{
  "main": {
    "endpoint": "https://runtime.example.invalid/runtime",
    "localApp": "owner",
    "targetEnvironment": "fixture-env",
    "authorization": "site-authorization-token",
    "createKey": "fixture-create",
    "queryKey": "fixture-query",
    "validateKey": "fixture-validate",
    "method": "GET",
    "targets": [
      {
        "stackName": "fixture-stack",
        "templateSha256": "274f02d703833f6b6fed849d06e7881bc18ac2bab26d24a4b48af38d290e32ec",
        "inputs": ["label"],
        "parameters": [{"key": "label", "type": "token"}],
        "outputs": [{"key": "result", "value": "fixture.value"}]
      }
    ]
  }
}
```

- `localApp` 必须匹配本地平台应用和模型步骤的解析后 `appid`。`targetEnvironment` 是模型步骤的解析后 `env`，省略时使用本地平台环境 ID。HTTPS 地址和静态授权令牌来自平台登记。连接使用系统 TLS 信任。服务收到重定向会停止该请求。
- `templateSha256` 是原始模板 UTF-8 字节的 SHA-256 小写十六进制表示。上例原文为 `resource "fixture" { label = "${var.label}" }`，无末尾换行。输入键的顺序、输出键和表达式须与登记一致。
- 可登记 `renderedSha256` 数组。每个值是最终提交的 `data.attributes.template_body` 解 Base64 后字节的 SHA-256 小写十六进制表示。计算包含变量默认声明、按列表顺序的输入替换、原模板所有换行、追加的 LF 及输出块。登记该数组时每次提交的最终字节须命中其中一个摘要。
- 若有动态输入而未登记最终摘要，`parameters` 须覆盖每个输入键。`token` 允许 1 至 128 个 ASCII 字母、数字、下划线、点或连字符，首位只能是字母、数字或下划线。`integer` 接受有符号 64 位十进制整数。`boolean` 接受 `true` 或 `false`。无输入的固定模板可省略这些字段。
- 模型的 `appid`、`env` 和 `stackName` 可包含部署参数引用。受理时先核对能确定的字面片段，执行时比对完整解析值。原业务环境名支持中文。保存校验使用登记应用和环境。执行前再次核对解析后的目标和参数。成功查询只将模型声明且登记的输出键交给部署作业，保留原 JSON 值类型。

原发布类 `SendHttpRequstUtil.sendRuntime` 和 `sendAPI` 通过属性 `roma.opsRuntimeUrl.api.type` 取得基础方法。在 GET 上调用 JDK 8 输出流写非空请求体时，实际请求为 POST。因此提交和校验使用 POST。无请求体的详情保留站点配置的 `method`，默认 POST，也可登记 GET。请求携带原 `appid`、`userid`、`appKey`、`authorization` 头。`X-HIC-Info` 为包含登记应用、环境和原操作人的 JSON 字符串。详情请求带 `jobId`。校验使用 `data.type=template`，提交使用 `data.type=stack`。

回环 HTTPS 测试可用 `go test -race ./internal/legacyappmodel -run '^TestXAC(Provider|Wire)' -count=1 -v` 复跑。
