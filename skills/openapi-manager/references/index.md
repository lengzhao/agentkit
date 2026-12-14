# 索引、认证和排障

## 索引 wiring 示例

```json
{
  "apis": {
    "petstore": {
      "path": "local:api/petstore.json",
      "baseUrl": "https://petstore.example.com",
      "prefix": "petstore__",
      "auth": { "type": "bearer", "token": "env:PETSTORE_TOKEN" },
      "bind": {
        "uid": { "from": "ctx:user_id", "in": "header", "name": "X-User-Id" }
      },
      "allowOperations": ["getPet"],
      "denyOperations": ["deletePet"],
      "timeoutSeconds": 30
    }
  }
}
```

新接入时命令里的 `path` 使用 local 路径，常用 `local:api/...` 或 `local:openapi/...`。`add -g` 成功后，运行时会在 global 索引中改写为 global 路径。

## api.json 字段摘要

| 字段 | 说明 |
|---|---|
| `path` | 指向 OpenAPI 文档（推荐） |
| `specFile` | `path` 的遗留别名 |
| `paths` | 遗留内联 paths；主流程使用 `path` |
| `baseUrl` | API 根；优先于 spec 的 `servers`；基址放 spec `servers` 或明文 |
| `prefix` | 工具名前缀，默认 `<name>__` |
| `headers` | 每次请求附带的静态 header |
| `auth` | `bearer` / `header` / `query` / `basic`；敏感值用 `env:NAME` |
| `allowOperations` / `denyOperations` | 按 `operationId` 白/黑名单 |
| `timeoutSeconds` | 单次请求超时，默认 30 |
| `bind` | 从 context 注入参数，并从模型 schema 隐藏 |

## bind 约定

- `from` 须带 `ctx:` 前缀，如 `ctx:user_id`、`ctx:metadata.org_id`。
- `in`：`path` / `query` / `header`；`name` 为 HTTP 字段名，省略时用 bind key。
- bind key 与 OpenAPI 参数名对应；ctx 值为空时请求会被拦截。
- 与 chat 平台的 `metadataHeaders` 对齐时，`from` 与配置须逐字一致。

## 动态工具命名

**`<prefix><operationId>`**（如 `petstore__getPet`）。输入 schema 由 parameters + `body`（requestBody JSON）组成。OpenAPI 的 `$ref` / `components` 由 kin-openapi 解析。

## Slash 命令

| 命令 | 作用 |
|---|---|
| `/openapi` | 已加载 API 与帮助 |
| `/openapi -u` | 重读索引与 spec，刷新动态工具；缺 `env:` 时输出 warning 并提示 `/env add KEY=<value>` |
| `/openapi add [-g] <name> <json>` | 追加条目；默认形式写 local，`-g` 形式从 local spec 提升到 global（校验、写盘、失败回滚） |

Agent 给出命令让用户执行；用户确认 `verified` 后，再说明工具已刷新。

## 常见错误

| 现象 | 原因 |
|---|---|
| `/openapi -u` → 0 APIs | 当前运行时只加载 global；使用 `/openapi add -g` 登记到 global，或启用 local 后重启 |
| `unsupported protocol scheme "env"` | 基址放 spec `servers` 或明文 `baseUrl`；secret 继续用 `env:VAR` |
| `add` 找不到 `path` | 先把 spec 写到命令里 `path` 指向的位置，再执行 `add` |
| global 侧 `$ref` 失败 | `add -g` 只复制主文件；依赖文件同步到 global 可解析位置 |
| 工具刷新状态存疑 | 以用户确认 `/openapi -u` 成功或 `add` 输出 `verified` 为准 |
| reload 后 warning: missing credentials | 按输出中的 `hint: /env add KEY=<value>` 配置凭据（或 export 环境变量），再 `/openapi -u` |
| 文件或对话出现 secret | 改成 `env:VAR`，由用户通过 credentials / 环境配置值 |
