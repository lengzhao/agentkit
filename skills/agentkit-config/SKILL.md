---
name: agentkit-config
description: 维护已有 AgentKit 进程的 YAML 实例图、模型路由、workspace、租户路径和配置生效方式。首次集成用 agentkit，单独修改 mcp.json 或 api.json 用对应专项技能。
---

# 维护已部署的 AgentKit

先确认运行目录、-base、-config 参数、overlay 顺序和当前租户。沿 runner → loop → agent 找到实际引用的实例，检查内联节点。仅调整生效路径上必要的字段。

- 查模型、提示词、实例 ID 或 preset 时读[实例与覆盖示例](references/instances.md)。
- 查本地和全局文件、子 Agent、密钥或多租户时读[工作区与访问范围](references/workspace.md)。不要仅凭当前目录推断租户根。
- 调整 MCP 或 OpenAPI 的文件列表时检查 enableLocal 和 files；具体协议字段分别由 mcp-manager、openapi-manager 处理。

## 配置模型

两层 YAML 在启动时合并，由 `pluginkit/build` 构造实例图，root 为 `runner.default`：

| 层 | 来源 | 说明 |
|---|---|---|
| L0 | `config.base.yaml` 或 `-base` 指定文件 | 默认实例图；以实际实例 ID 为准 |
| L1 | `config.yaml` 或 `-config` 路径 | 用户 override；同 id 与 L0 **深合并**（`use` 变更时整颗替换） |

合并规则：

1. 先 L0，再按顺序合并 L1 overlay；`-config` 逗号分隔多文件时，**后面的覆盖前面的**。
2. **实例级**：L1 与 L0 同 id 且 `use` 不变时，`config` / `deps` 递归深合并；`use` 变更则整颗节点替换。
3. **字段级**（深合并时）：标量覆盖；列表整体覆盖；`key+: [...]` 追加；`key-: [...]` 按值删减列表元素；`key: null` 删除 map 键。同一 overlay 内顺序：覆盖 → `+` → `-`。
4. 节点可 `extends: other.instance.id` 继承另一实例（YAML 层展开，需无环）。

## 生效与验证

| 改动 | 生效方式 |
|---|---|
| `config.yaml`、preset、`.env`、Go 插件 | **重启进程** |
| `mcp.json` | 请用户执行 **`/mcp -u`**（或 `/mcp add`） |
| `api.json`、`api/*.json` | 请用户执行 **`/openapi -u`**（或 `/openapi add`） |
| `agents/*.md`、`skills/*/SKILL.md`、`AGENTS.md`、`memory.md` | **下一轮**自动从磁盘读取，无需重启 |
| `workflows/*.json`（及旁路脚本） | **Provider 每轮重读**（`workflow__*` 工具列表下一轮更新），无需重启 |

先检查合并后的依赖、禁用节点和权限范围。Go 变更需先重编译部署。用实际工具列表或无副作用的回合验证；若没有重启或刷新权限，交付待执行命令并注明当前状态。
