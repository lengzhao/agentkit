---
name: openapi-manager
description: 把 REST 接口或 OpenAPI 规范接入 AgentKit 动态工具，维护 api.json、operationId、认证和 bind，排查 /openapi 加载错误。
---

# 管理 AgentKit OpenAPI 工具

1. 查看 openapi.default.config.files 和 enableLocal。L0 默认只列 global:api.json。本地登记需开启 enableLocal 并在 files 中列出 local:api.json。同名 API 按 files 顺序取第一个。租户私有请求不能自动改成全局登记。
2. 新接入或更新时读[登记与更新](references/registration.md)。先核对目标服务、operationId 和允许的请求范围。将 OpenAPI 3 规范与索引分开保存。只允许所需操作，凭据用 env: 引用，可信身份通过 bind 绑定。
3. 需要字段、认证、命名或错误排查时读[索引和排障](references/index.md)。全局登记会影响其他租户，且只复制主规范文件；先检查共享授权和外部 $ref。
4. 手改索引或规范后执行 /openapi -u。登记返回 verified 时已完成重载。检查工具列表，区分登记成功与真实 API 调用成功。未经授权不要用写操作测试。
