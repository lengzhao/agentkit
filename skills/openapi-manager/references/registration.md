# 登记和更新 API

## 统一接入流程

适用于当前租户和 global 接入；差别只在最后给用户默认形式还是 `-g` 形式。

1. **Agent 落盘 local spec**

   将 OpenAPI 3 写到 local workspace 内，常用路径：

   - `api/<apiName>.json`（仓库测试夹具惯例）
   - `openapi/<apiName>.openapi.json`（部分部署约定）

   spec 内保留 `servers`、`paths`、`operationId`。`auth`、`bind`、`baseUrl` 等 wiring 写在索引命令里。

2. **让用户登记索引**

   给用户一条可复制命令；JSON 只写 wiring + `path`：

   ```text
   /openapi add petstore {"path":"local:api/petstore.json","prefix":"pet__","auth":{"type":"bearer","token":"env:PETSTORE_TOKEN"},"allowOperations":["getPet"]}
   ```

   若要登记为 global，只改命令形式，`path` 仍指向 local spec：

   ```text
   /openapi add -g petstore {"path":"local:api/petstore.json","prefix":"pet__","auth":{"type":"bearer","token":"env:PETSTORE_TOKEN"},"allowOperations":["getPet"]}
   ```

   - 默认形式：写当前租户 `local:api.json`。
   - `-g` 形式：运行时复制主 local spec 到 global 相同相对路径，并把索引条目改写为 global 路径。
   - `path` 用运行时可解析的 local 路径，常用 `local:api/...` 或 `local:openapi/...`。
   - 成功输出含 `verified` 时，已完成校验并重载。

3. **处理凭据**

   索引里的 `env:VAR` 需要用户配置 credentials / 环境。改 credentials 插件配置通常需要重启；若部署提供 `/env add VAR=value`，可让用户按部署能力设置。

4. **验证工具**

   确认 `add` 成功后，在获准的测试环境用只读操作验证 `<prefix><operationId>`，例如 `pet__getPet`。

## 登记模式

| 用户意图 | Agent 写 spec | 给用户的命令 | 结果 |
|---|---|---|---|
| 当前租户私有 | `local:api/<name>.json` 或 `local:openapi/<name>.openapi.json` | `/openapi add <name> <json>` | 写入 `local:api.json` |
| 全员共享 / bootstrap / 运维 global | 同上，仍是 local spec | `/openapi add -g <name> <json>` | 复制主 spec 到 global，并写入 `global:api.json` |

`add -g` 只提升主 spec 文件；同级 `$ref` 依赖需要同步到 global 可解析位置。

## 更新已有 API

- 更新也优先改 local spec；需要 global 生效时，让用户重新执行 `/openapi add -g <name> <json>`。
- 手动改已加载的 spec 或 `api.json`：改完后请用户执行 `/openapi -u`。
- 用 `/openapi add` 成功且输出含 `verified`：已校验并重载，可直接进入工具验证。
- 改 `openapi.default`、`workspace`、credentials 插件配置：需要重启。
