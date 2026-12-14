# 嵌入 Go 应用

只需要独立进程时，沿用 cmd/agent。已有服务需要拥有取消和停止流程时，复制 [embed.go](../assets/embed.go) 到应用的 internal/agenthost，按需要调整包名。使用与配置同一版本的 github.com/lengzhao/agentkit，沿用其 go.mod 对 PluginKit 的版本要求。将 config.base.yaml 和需要的 overlays 随应用部署，显式给出文件路径。模块依赖不会自动把这些文件放入工作目录。

## 先在宿主执行离线回合

保留示例包名 example，按宿主模块名导入 internal/agenthost。下面路径相对于进程工作目录。将 AgentKit 源码中的 config.base.yaml 和 presets/smoke-no-api-key.yaml 保持原布局，技能中的 [chat.yaml](../assets/chat.yaml)、[assistant.yaml](../assets/assistant.yaml)、[demo.yaml](../assets/demo.yaml) 放在工作目录。无需真实密钥。

```go
return example.Run(ctx, "config.base.yaml", "presets/smoke-no-api-key.yaml",
    "chat.yaml", "assistant.yaml", "demo.yaml")
```

看到 AgentKit ready 且 Run 正常返回后，再将 [echo.go](../assets/echo.go) 复制到同一个包，放入 [echo.yaml](../assets/echo.yaml) 和 [demo-echo.yaml](../assets/demo-echo.yaml)，重新编译后改用下面的调用。

```go
return example.Run(ctx, "config.base.yaml", "presets/smoke-no-api-key.yaml",
    "chat.yaml", "assistant.yaml", "echo.yaml", "demo-echo.yaml")
```

检查会话里 call-echo 的工具结果包含 hello。最后的固定回复本身无法证明工具成功。改为业务查询时，同步替换注册 kind、工具名、输入和预期结果。独立包的注册方法见[插件开发](plugins.md)。

## 切换到 HTTP 服务

移除 CLI、脚本和无密钥覆盖。按下列顺序加载，保留工具限制。没有自定义工具时省略 echo.yaml。

```go
return example.Run(ctx, "config.base.yaml", "presets/chat-api.yaml",
    "service.yaml", "assistant.yaml", "echo.yaml")
```

service.yaml 由宿主维护。当前 chat-api.yaml 默认监听 :8030、apiToken 为空并开启 debugUi。启动前将 platform.default.config.listenAddr 限制在 127.0.0.1:8030、关闭 debugUi 并配置认证，核对租户与模型凭据。单独审查平台命令、文件上传和管理权限。assistant.yaml 只限制助手工具和调度，仍需存储会话。检查最终图只挂载目标工具，拒绝 Shell、文件和其他未授权操作。

- Run 接管所选平台的接收循环。服务已有 HTTP 路由时，先评估 chat-api；若必须沿用自有入站和投递协议，再适配 Platform。不要为每个 HTTP 请求重建 Runner。
- 由宿主传入可取消的 context，退出时取消并等待 Run 返回。示例用独立限时上下文执行 Stop，保留运行和关闭错误。宿主负责处理信号及区分正常取消和业务失败。
- 保留 envelope 中的会话、投递目标、workspace 和执行身份；让 Runner/Loop 负责保序、取消和会话记录。验证同会话顺序、不同租户隔离与取消后资源回收。
- 示例导入完整 plugins 以注册可用 kind。若目标是缩小二进制，还需在宿主逐项导入实际图依赖的注册包并验证构建。仅缩减 YAML 的工具列表不会减少编译依赖。
