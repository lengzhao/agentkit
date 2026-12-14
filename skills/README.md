# AgentKit Skills

Start with [agentkit](agentkit/SKILL.md). Copy the entire directory, including references and assets, into your coding assistant’s skill directory. The other five bundles are optional. The guides are in Chinese.

## 安装

开发者从仓库根目录执行下列命令，将完整主技能装到个人技能目录。示例使用 ~/.agents/skills，也可将 dest 改为你的编程助手实际扫描的目录。已有同名目录时先比较版本，避免覆盖自己的修改。

```sh
dest="$HOME/.agents/skills"
mkdir -p "$dest" && test ! -e "$dest/agentkit" && cp -R skills/agentkit "$dest/"
```

让编程助手重新发现技能，确认列表中出现 agentkit。也可以直接让助手阅读此仓库的 skills/agentkit/SKILL.md。建议技能与项目依赖使用相同版本。安装技能不会安装 Go 模块或启动服务。

试试这些请求：

- “用 AgentKit 跑一次无密钥对话，确认得到 AgentKit ready。”
- “把 AgentKit 嵌进现有 Go 服务，只给主助手两个查询工具，保留宿主的退出流程。”
- “为飞书机器人接入订单 API，限制到只读操作，先给出本地验证方法。”

## 按需选装

| 完整目录 | 适用对象与场景 |
|---|---|
| [agentkit](agentkit/SKILL.md) | 开发者入口，选型、最小配置、Go 集成、插件与诊断 |
| [tool-developer](tool-developer/SKILL.md) | 编写和测试原生 Go 工具 |
| [agentkit-config](agentkit-config/SKILL.md) | 维护运行中的实例、路径和配置 |
| [mcp-manager](mcp-manager/SKILL.md) | 管理 MCP 服务和工具发现 |
| [openapi-manager](openapi-manager/SKILL.md) | 登记 REST 接口、认证与操作白名单 |
| [workflow-manager](workflow-manager/SKILL.md) | 编排和试跑 JSON 工作流，含模板 |

## 让 AgentKit 自己读取技能

运行时读取目录由 skills.default.config.dirs 决定。默认 workspace 下，L0 按顺序查找项目的 .agentkit/skills 和个人的 ~/.agentkit/skills，同名取第一个。将所需的完整目录复制到其中一个位置，例如在目标项目放置 .agentkit/skills/workflow-manager/SKILL.md，并保留 references 和 assets。

coding preset 还优先扫描项目根目录的 skills。只从可信项目加载技能。多租户部署按实际 workspace 解析路径，跨租户共享前先检查内容。确认 prompt.skills.default 与 tool.skill.default 均在当前助手的依赖图中，下一轮检查能否发现并加载。主技能的精简对话示例刻意不启用这些工具。

## 验证

从仓库根目录运行 `scripts/test.sh unit`，检查技能元数据、包内相对链接、JSON 格式、Go 示例和离线装配。修改装配后再运行 `scripts/test.sh integration`。手动复验见[快速开始](agentkit/references/quickstart.md)。
