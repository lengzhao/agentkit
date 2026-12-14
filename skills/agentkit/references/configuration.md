# 配置与诊断

从启动命令确认 -base、-config 和工作目录。默认图在 config.base.yaml，入口 runner.default。L1 文件按给定顺序覆盖。维护已有进程可进一步使用 agentkit-config。

1. 追踪 runner.default → loop.default → 实际 agent → llm、prompt、tools。平台在 runner 的 platform 依赖。检查内联实例，避免改了同名但未被引用的节点。
2. 同 id 沿用 use 时递归合并 config 和 deps；变更 use 会替换实例，需补齐依赖。列表直接赋值会覆盖；用 tools+ 追加，用 tools- 按值删除。extends 用于复用已有实例，避免循环。禁用实例后检查所有引用和必需依赖。
3. 调整权限时分别检查 tools、toolPacks、dynamicTools、子 Agent、workflow 和平台命令。只从提示词删掉描述不能禁用工具。修改模型时检查当前 agent 的 llm 依赖，L0 主助手经 llm.fallback，精简示例直接用 llm.default。
4. 对照 config.base.yaml、docs/config-catalog.zh.md 和插件 Deps 的 JSON tag。用目标二进制的 config validate 检查图，再用同一组 overlay 做实际启动验证。验证失败时先查首个被禁用的节点、缺少的环境变量名、未知 kind、缺失依赖和列表覆盖。诊断输出中隐藏令牌和私有数据。
5. 进程未看到更新时，检查配置路径、workspace 和覆盖顺序。YAML 改动需重启，Go 改动需重编译部署；已启用的 MCP 和 OpenAPI 可分别通过 /mcp -u 与 /openapi -u 刷新。确认生效后再报告成功。
