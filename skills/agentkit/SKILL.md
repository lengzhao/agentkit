---
name: agentkit
description: 用 github.com/lengzhao/agentkit 在 Go 项目中搭建 Agent。首次运行、嵌入 Runner、选择 preset、组合模型与渠道、裁剪工具权限或评估是否要开发插件时使用。
---

# 按需接入 AgentKit

先从项目的 go.mod、现有启动命令和配置识别版本、运行目录与入口。用户已有应用时保留它的生命周期和部署方式。区分“用 AgentKit 开发应用”和“让一个运行中的 AgentKit 读取 skill”。安装本指南不会向运行中进程授予工具权限。

按当前任务打开下列文件，链接相对于本技能目录。需要源码时，在 AgentKit 仓库根目录操作；下游 Go 工程可用 `go list -m -f '{{.Dir}}' github.com/lengzhao/agentkit` 定位已安装版本，勿修改模块缓存。缺少源码时取与目标版本匹配的仓库副本。

| 用户想做什么 | 从哪里开始 |
|---|---|
| 跑通第一次对话、去掉 Shell 和文件工具 | [快速开始](references/quickstart.md) |
| 让现有 Go 服务启动和关闭 Runner | [Go 集成](references/integration.md) |
| 接入模型、飞书、API、子 Agent、定时任务或多租户 | [能力与 preset 选择](references/capabilities.md) |
| 修改默认值、限制权限或排查启动失败 | [配置和诊断](references/configuration.md) |
| 写自有工具或替换一个组件 | [插件开发](references/plugins.md) |

先确定入口、允许的操作、数据作用域以及能否等待人工确认。优先复用已启用的实例、preset、工作流和现有协议。只为尚未覆盖的业务逻辑写 Go 插件。若专项 skill 已安装，按能力表选用；缺少时直接使用本包示例和目标版本源码。

交付时列出实际改动、启动目录与命令、所需环境变量名以及验证结果。分别说明通过配置检查、完成本地回合和真实渠道联调的情况。只在授权范围内使用真实凭据、发送消息或启用后台任务。
