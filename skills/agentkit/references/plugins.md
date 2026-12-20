# 开发插件

先比较 MCP、OpenAPI、workflow、现有插件和 preset。需要直接调用进程内业务代码时，参考 [echo.go](../assets/echo.go) 和 [echo.yaml](../assets/echo.yaml)。

1. 在宿主模块中新建独立包，复制 echo.go 并修改包名、kind、模型工具名和输入输出。宿主入口匿名导入该包，让 init 注册生效。示例 kind 是 tool/demo-echo，实例是 tool.echo.demo，模型调用名是 demo_echo。普通 cmd/agent 未导入示例包。
2. 用具名 Config 接收设置，Deps 字段按 JSON tag 从配置图注入。构造阶段只组装依赖。通过注入的 workspace、filesystem、credentials 访问资源，执行时传递 ctx 并处理取消。后台活动绑定到宿主生命周期。
3. 在 [assistant.yaml](../assets/assistant.yaml) 之后加载 echo.yaml。完整离线调用见 [Go 集成](integration.md)。只追加到主工具集，保留已有策略。多个静态工具用 toolPacks，动态目录用 dynamicTools。需要其他插件时，从被替换节点的消费方接口出发，核对同类实现的注册函数和依赖，保持对外契约。
4. 在 AgentKit 仓库内贡献插件时遵循 AGENTS.md，执行 go generate 更新注册导入、go run ./scripts/gen-config-catalog 更新配置目录。下游宿主自行导入自有插件，无需修改上游。
5. 单测覆盖合法输入、错误、取消和权限边界。用生产装配路径测试工具发现与调用。在 AgentKit 仓库运行 scripts/test.sh unit；涉及装配再运行 scripts/test.sh integration。
