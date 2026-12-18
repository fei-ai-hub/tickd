# 签到插件字段类型扩展设计

> 日期：2026-12-18

## 目标

在不修改 tickd 框架代码的前提下，让需要额外参数（布尔开关、枚举选项、默认值）的签到插件通过 manifest 声明结构化表单字段。

## 范围

- 保留现有字段到环境变量的映射机制和 secret/file 安全规则。
- 新增 `select`、`checkbox` 字段类型。
- 为所有非 secret/file 字段新增可选 `default`；为 `select` 新增 `options`。
- 后端负责必填、选项、布尔值和默认值校验；前端只负责按 manifest 渲染。
- NodeSeek 的 `NODESEEK_RANDOM` 迁移为下拉选择。

## 设计

### manifest

```json
{
  "key": "NODESEEK_RANDOM",
  "label": "签到奖励",
  "type": "select",
  "options": [
    {"value": "true", "label": "随机奖励（默认）"},
    {"value": "false", "label": "固定 5 鸡腿"}
  ],
  "default": "true",
  "help": "选择随机奖励；固定奖励为 5 鸡腿。"
}
```

`checkbox` 字段：

```json
{"key": "FEATURE_FLAG", "label": "启用某功能", "type": "checkbox", "default": "true"}
```

### 校验规则

- `type` 支持 `text`、`password`、`textarea`、`select`、`checkbox`，默认 `text`
- `select` 必须提供 1~100 个 `options`；每项 `value`、`label` 非空且 `value` 不重复；`default` 若提供必须等于某个 `value`
- `checkbox` 不接受 `options`；`default` 若提供只能是 `true` 或 `false`（规范化为小写）
- 非 `select` 字段拒绝 `options`
- 非 secret/file 字段 `default` 最长 4096 字节且不能包含 NUL；secret/file 字段禁止 `default`
- `secret` 字段只允许 `text`/`password`/`textarea`（`select`/`checkbox` 不接受 secret）
- 保存值时：
  - `checkbox` 空值使用 `default`，否则 `false`；只接受 `true`/`false`，必填表示必须为 `true`
  - `select` 空值使用 `default`；非空值必须在 `options` 中
  - 其他字段空值使用 `default`
  - 必填字段最终为空返回 `400 invalid_request`（字段 `values.<key>`）
  - 已配置任务的 UI 显示已保存值；未配置时显示默认值

### API / Web UI

- `GET /api/v1/checkins` 的字段对象新增 `default` 和 `options`（`options` 仅 `select` 返回）。
- UI：
  - `select` 渲染原生 `<select>`，`default` 预选；无默认值的可选下拉提供空选项
  - `checkbox` 渲染复选框，提交 `"true"` / `"false"`；按已保存值或 `default` 回填
  - `text`/`password`/`textarea` 按 `default` 回填（secret/file 不预填）
  - `password` / `textarea` 保持现有行为

## 兼容性

- 旧插件 manifest 只有 `text`/`password`/`textarea`，行为不变。
- 旧任务缺少新增字段值时，UI 显示字段默认值；保存时按后端规则落为任务环境变量。
- NodeSeek 脚本已兼容 `NODESEEK_RANDOM=true/false`，无需修改脚本。

## 验证

- `internal/checkin`：select/checkbox/options/default 校验和 NodeSeek manifest 解析。
- `internal/service`：默认值回填、非法 select/checkbox 值拒绝、必填与旧 secret/file 行为保持。
- `internal/httpapi`：字段 DTO 返回 default/options，保存校验错误字段路径。
- UI E2E（CI fixture）：select/checkbox 默认值和保存值；NodeSeek manifest 解析测试。
- 全量 `make check`、`make test-race`、`make test-e2e`、版本一致性校验。
