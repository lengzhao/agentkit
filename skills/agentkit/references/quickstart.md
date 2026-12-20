# 第一次对话

在 AgentKit 源码根目录使用 go.mod 要求的 Go 版本。独立安装时，将下方 `skills/agentkit/assets` 换成安装包 assets 的绝对路径。先确认当前目录的配置和 workspace 可用于测试。

```sh
go run ./cmd/agent -config presets/smoke-no-api-key.yaml,skills/agentkit/assets/chat.yaml,skills/agentkit/assets/assistant.yaml,skills/agentkit/assets/demo.yaml
```

[demo.yaml](../assets/demo.yaml) 显式设置 CLI 首条消息和脚本回复。应看到 `AgentKit ready` 并正常退出。它验证本地装配和回合执行，未调用真实模型。

[chat.yaml](../assets/chat.yaml) 选择单轮 CLI。[assistant.yaml](../assets/assistant.yaml) 只保留一个 assistant，关闭调度和启动脚本，替换主工具集，去掉文件、Shell、动态工具和委派。它保留会话存储及压缩等基础设施，仍会读写运行状态。此配置不提供系统级沙箱，也不加载运行时 skill。

接真实模型时移除脚本覆盖，在可信环境中配置目标版本模型依赖的密钥，检查 llm.router、llm.review 与压缩模型后执行：

```sh
printf '只回复 OK\n' | go run ./cmd/agent -config skills/agentkit/assets/chat.yaml,skills/agentkit/assets/assistant.yaml
```

需要项目读写时再选择 presets/coding.yaml；先检查文件根、Shell 工作目录和项目内的本地配置。参见[能力表](capabilities.md)。
