# 工作区和访问范围

可改的运行时文件（路径经 workspace 解析）：

| 类型 | 典型路径 |
|---|---|
| L1 override | `config.yaml`（工作目录或启动时指定） |
| MCP | 默认仅 `global:mcp.json` → `~/.agentkit/mcp.json`；本地还需开启 `enableLocal` 并在 `files` 列出 `local:mcp.json` |
| OpenAPI | 默认仅 `global:api.json`；本地配置见 coding preset 的 `enableLocal` 和 `files` |
| 子 agent | `local:agents/*.md`、`global:agents/*.md` |
| Skills | `local:skills/`、`global:skills/`（coding 另含项目目录） |
| Workflows | `local:workflows/`、`global:workflows/`（见 skill `workflow-manager`） |
| 密钥 | `local:.env` 或进程环境变量 |

Preset（`-config presets/...`）在**启动参数**里指定，改 preset 同样需要改启动命令并重启。

## Workspace 路径

`workspace/default` 定义两个根：

- **global**：`~/.agentkit`（跨项目共享）
- **local**：`<cwd>/.agentkit`（项目/租户私有）

通过 `scope` 选择默认根（常见 preset 用 `local`）。

| 写法 | 含义 |
|---|---|
| `sessions` | 相对当前 scope 默认根 |
| `global:skills` | `~/.agentkit/skills` |
| `local:skills` | `<cwd>/.agentkit/skills` |
| `local:../skills` | `<cwd>/skills`（随仓库提交） |
| `work` | scope 根下的 `work/` 子目录 |

文件根由 `filesystem.local.default.config.root` 控制，Shell 工作目录由 `tool.shell-bash.default.config.workDir` 控制。L0 两者均为 work，且文件系统开启 unrestricted。工作目录不能替代权限隔离。状态文件另走 filesystem.local.state。

L0 按 `local:skills → global:skills` 查找；coding 按 `local:../skills → local:skills → local:../.cursor/skills → global:skills` 查找。同名先命中者优先。

## 子 Agent

定义文件放在 `local:agents/` 或 `global:agents/`。每个子 agent 一个 `agents/<name>.md`（frontmatter + 指令正文）。主 agent 通过 `delegate` 委派；子 agent 工具集为只读 fs + web。

新增或修改子 agent 定义后**下轮自动生效**，无需重启。详见 `docs/guides/subagent.zh.md`。

## 多租户

多租户部署使用 `workspace/tenant`：

- 每租户独立 local 根（默认 `~/.agentkit/tenants/<租户键>`）
- `AGENTS.md`、`memory.md`、`skills/` 在 local 根，需核对租户文件权限；shell 默认 cwd 为 `work/`
- 共享资源（skills、mcp.json）放 `global:` 路径

## 密钥与敏感信息

- API Key 通过环境变量注入，配置中引用 `env:OPENAI_API_KEY` 等。
- 可从 `local:.env` 加载；改 `.env` 后同样**需要重启**。
- **不要把明文 secret 写进配置文件或提交到 git**。
