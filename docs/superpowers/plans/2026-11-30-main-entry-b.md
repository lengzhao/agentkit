# AgentKit 真正 app.Main / main 配置入口实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use executing-plans inline in the current session, followed by one independent whole-branch review. 用户已授权在本会话顺序实施。

**Goal:** 实施已选 B，真正通过 app.Main、bootstrap 和 main 配置图启动，同时保留旧命令、配置和生命周期。
**Architecture:** 应用宿主 profile -> launch.Launcher -> 原命令适配 -> RunMain -> Runnable main -> 原 Runner 图。共同宿主前置先单独落地；两个消费方无需彼此等待新版本。
**Tech Stack:** Go1.26.1、PluginKit 共同宿主正式发布版（v0.2.0 不足），标准 flag。
**Spec:** [具体设计](../specs/2026-11-30-main-entry-b-design.md) 及其中引用的共同宿主设计。

## Global Constraints

- 只在获得具体设计与执行授权后改代码。当前不执行本计划。
- 不改变 AgentKit Runner/cap 契约、业务配置形状、Result identity、原错误/退出/日志/IO 语义。
- main 必须真实图装配并实际 Run，不能 WithInstance 包装替代 B；配置和业务实例不放 context/全局请求缓存，不序列化 IO、Result 或已解析凭据。
- 单一 Runner owner；独立 Background Stop，3 秒预算与原采样点不变，Stop 失败仍 warning-only。构造和帮助无业务资源副作用。
- 测试先锁定原行为；新能力 RED->GREEN；旧行为不能通过改 golden/预期来消除真实回归。
- 发布前置、实现、验证、审查、提交、合并、发布和环境验收分别记录。

## Review Focus

1. 通用帮助/信号/退出策略不抢占原 CLI，所有内部 os.Exit 移到唯一宿主后仍保持 code 和输出。
2. 显式参数/清单/env/default 优先级、空值/false、cwd 相对路径与 help 无 IO。
3. 同一 Result、贡献/init hooks、动态装配、可选 main 依赖不丢失，内部图无重复 Prepare/Close。
4. 取消采样点与独立 Stop、失败/异常路径资源 owner、部分初始化不泄漏。
5. 注册无导入环、借用 IO 不关、不串 invocation、未知框架 cleanup 不吞、凭据和日志不泄漏。

## Task 1: 锁定原 CLI 和共同宿主前置

**Files:** cmd/agent/main_test.go、config 命令现有测试；PluginKit 独立分支的 app/main.go、bootstrap.go、app/launch/main.go 及测试。
**Interfaces:** 共同设计的 HostProfile、可选 profile Main、InvocationReceiver、RunMain；AgentKit Runner 契约不变。
- [ ] 实施授权后核对 main/PR/工作区；在独立 worktree 建迁移分支，不 stash/覆盖原 LLM 和文档修改。
- [ ] 在旧 AgentKit 跑 scripts/test.sh unit/integration；子进程固定普通前台、-h/--help、未知 flag、config 的 help/缺参/错误、-manager 的参数和退出路径，保留原输出流、code、阶段和日志。纯重构特征测试应先在原实现 GREEN，不伪造 RED。
- [ ] 共同宿主特性先在 PluginKit 独立实现：新 profile/IO bridge 行为先测试 RED，再最小实现 GREEN；零选项 Main 默认行为回归、Root.Run 真调用、IO 借用与隔离、清理后 Finish、非标准 code/错误单次报告、父取消/子取消区分。无 build 核心修改。
- [ ] 对 Main 函数值类型变化按共同设计公开评审，未批准则停在设计；单独审查并发布正式版本后再升级 AgentKit go.mod/go.sum。禁止永久 replace 或依赖未发布 SHA。
- [ ] 提交宿主能力与 AgentKit 依赖升级为可独立审阅的提交；记录正式版本和摘要，不将 v0.2.0 当成已支持 profile。

## Task 2: 提取 config/Manager 命令和宿主终态

**Files:** runtime/command/config/*、runtime/application/launcher/*、startup/result.go；cmd/agent/config.go/main.go/startup_log.go。
**Interfaces:** 命令只接 Invocation、返回本项目终态/错误；最终 Finish 为唯一打印与 os.Exit 边界。
- [ ] 先覆盖 dump 的 redact/no-redact/-o、describe/scaffold/validate、缺参/未知命令、ErrHelp 和错误输出，预期来自原子进程，不从新 formatter 推导。
- [ ] 迁移命令实现，去除内部 os.Exit/log.Fatal/ExitOnError，ContinueOnError 显式恢复原 0/1/2 语义；配置/业务错误仍携带原 cause。保留重复日志的旧可观察顺序，不让宿主额外叠加框架前缀。
- [ ] Manager 仍调用原 manager.Run/Options/ValidateBuild；不替换成 PluginKit 的标准 manager 命令而改变参数、初始文档及信号行为。
- [ ] 新终态 adapter 只解本层已知 bootstrap/main 操作，不用深层 UsageError 搜索或吞 cleanup；测相同业务 error 嵌套在 Runner 下仍保持失败，Stop warning 不改变 code。
- [ ] 跑受影响包测试及官方 unit；提交 refactor(agent): extract startup commands and terminal reporting。

## Task 3: 实现真正 Runnable main 与显式 IO

**Files:** runtime/application/main/*.go、plugins/app/main/*、生命周期测试；保留 config/*、runtime/runner/* 业务实现。
**Interfaces:** New(Config) -> Runnable 的注册适配；具名 InvocationReceiver；Config 是 basePath/overlayPaths 等非秘密元数据。
- [ ] 先写 main 图集成测试：真实 PluginKit 装配 main，Run 调用既有 LoadDocument/Build，原始同一 Result 到 Runner，贡献/init/shutdown 不漏；新 kind 缺失时 RED，再实现最小 New/Run。
- [ ] New 不读文件、不起 goroutine、不做 OS 操作；端口在 Run 前由 RunMain 绑定，未绑定明确错误；返回时释放 IO 引用但不 Close。
- [ ] 应用 main 在 Run 内沿用旧 NotifyContext 位置与注册策略，主 scope 不因子信号被反向取消；Runner 不额外订阅。保留 load/build/run/Stop 日志和 3 秒独立 Stop，一次且只一次。
- [ ] 单独测 Run 返回前取消、Run 后 Stop 中取消、deadline、纯业务失败、Stop warning、Build 失败不调用 Stop、正常信号、Run panic 的旧行为。AgentKit runFailed 在 Stop 前冻结，不能被较晚取消改写。
- [ ] 不将内部图切换 WithRoot，不给 main 增加重复 Stop 的 Close；提交 feat(agent): add runnable application main plugin。

## Task 4: bootstrap、main 清单与 CLI 切换

**Files:** startup/profile.go、runtime/application/launcher/*、plugins/app/launcher/*、cmd/agent/main.go、插件导入与目录生成文件、docs/examples（仅实施时新增配置样例）。
**Interfaces:** bootstrap 根是 launch.Launcher；业务独立图根 main 是 Runnable；使用正式 RunMain，禁止以 WithInstance 代替图。
- [ ] 写默认调用、config、Manager、-help 的 launcher 用例，新 launcher kind 缺失先 RED。注册适配只做登记，不引入 runtime -> plugins/startup 循环。
- [ ] 引入可选 --app-config；Source.Load/Decode 只在前台选择后运行；默认图每次 fresh。测试 help 不碰不存在清单/业务文件；CLI 显式空 overlay、日志 false/默认、无显式 flag 时清单生效、相对路径 cwd、非法/重复 main、非 Runnable、未知 kind、私有依赖。
- [ ] Visit 驱动内置 kind 元数据覆盖；自定义 Runnable kind 与显式内置业务 flags 冲突时报用法错误，不猜其配置 schema。
- [ ] cmd main 真正切换 app.Main(startup.Profile())，profile 关闭标准帮助/前缀截取和通用信号策略；所有原 config/Manager 路由经 bootstrap。删除已迁出的旧执行副本，保留必要公共库入口。
- [ ] go generate 更新 plugins/all.go，按仓库命令更新 config catalog；核对 kind 增量及默认值，不能手改 golden 掩盖错误。提交 feat(agent): route startup through app.Main and main configuration。

## Task 5: 行为对照、文档与独立审查

- [ ] 使用旧基线和新分支分别构建子进程，比较命令输出/退出码/资源事件；只正规化时间戳、临时路径，不能删掉真实阶段差异。
- [ ] 全量 scripts/test.sh unit、integration；按 CI 验证 Linux/macOS，可用平台之外写明仅编译。配置样例真装配、帮助不触发业务实例、退出前 Stop 恰好一次。
- [ ] 更新 README、配置/插件目录和架构中“只构造”的过时表述，明确外层应用 main 受管、内部 Runner 图仍裸 Build；列出应用配置与业务 overlay 的区别。
- [ ] 新鲜上下文独立审查共同设计约束及下列 Review Focus，修复有效问题，以 RED->GREEN 和全量通过为证据。审查发布依赖不带 replace/未发布代码、本地 LLM 差异未混入。
- [ ] 交付变更与验证；合并、应用发布和其他仓升级需后续明确授权，本计划不自动执行。
