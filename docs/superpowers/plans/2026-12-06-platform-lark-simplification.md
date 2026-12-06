# Platform / Lark implementation plan

依据：本聊天中已确认的分析与执行顺序。保持根包及 cap/* 公共契约，原配置及路由行为；任何公共契约变更另行确认。

## 1. 生命周期与错误传播
- [x] 先用真实占用端口、失败 WebSocket 端点证明 Receive 必须返回传输错误。
- [x] 传输运行错误交给平台 owner；退出时取消、停止 ingress、清理附件和卡片 timer、关闭传输。
- [x] 卡片后台处理接入现有 KeyedExecutor，保留审批直通；验证取消与队列拒绝。
- [x] multiplex 转发 inbox 时响应取消，验证阻塞发送可退出。

## 2. Scope 校验
- [x] 在 resolved 配置上沿 runner -> platform/multiplex -> leaf 校验有效 slash scope 与 runner scope。
- [x] 覆盖默认值、显式 runnerSessionScope、内联/引用、extends/overlay、禁用与裁剪。
- [x] 不增加匿名运行时接口或重复 registry；不修改根包/cap。

## 3. 附件机制收敛
- [x] 保留策略差异，统一缓冲 entry、锁、TTL 与资源清理，先用边界测试保护 owner/队列拒绝/命令/会话切换。
- [x] 优先将新下载附件统一暂存并交既有 turn-time materialization；如 cwd 固定语义需要公共契约变更，提交具体方案再继续该部分。
- [x] 不通过重读临时文件再生成 upload 来重复暂存；对接现有 InboundUpload。

## 验证
- [x] 定向 race 测试。
- [x] scripts/test.sh unit。
- [x] scripts/test.sh integration（配置校验）。
- [x] 独立代码审查，修复实质问题；不推送或合并。

## 进展与决策
- 已建 codex/platform-lark-lifecycle 分支；初始工作区干净。

- 生命周期三个回归先失败（Receive 隐藏端口冲突/WS 鉴权失败、卡片处理脱离取消），修复后定向 race 通过。
- Scope mismatch 回归先失败，修复后配置包全部测试通过。
- 附件队列拒绝及暂存 source 直传回归先失败，修复后通过；并发追加附件提交回归先失败，修复后通过。
- 决策：保留已保存附件的 ingress cwd 固定语义，暂不将这类引用改为 turn-time 新写入，避免改变行为；两种表示共用缓冲表、TTL 和提交清理。
- 决策：不改根包/cap，不新增跨插件接口；scope 在最终配置图上校验。
- 最终完整 `bash scripts/test.sh unit`、`bash scripts/test.sh integration` 均通过；定向 race 通过。独立审查提出的三个问题已通过失败回归验证并修复。未验证真实 Lark 环境。

- 独立审查三个发现均补了失败回归并修复：multiplex 单值依赖绕过校验、runner 单元素数组依赖被拒绝、multiplex 取消丢弃上传时缺少释放。
- 重叠消费快照增加 offset 校验，防止旧提交删除后来追加的输入。
- 配置目录重新生成的唯一差异是现有 allowedModels 类型显示由 json.RawMessage 变为 jsontext.Value（当前工具链的类型别名展开），无配置 schema 调整。
