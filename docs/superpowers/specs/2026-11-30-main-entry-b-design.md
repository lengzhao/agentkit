# AgentKit 真正 app.Main 与 main 配置入口设计（B）

状态：用户已批准具体设计并授权顺序实施、独立审查和 PR。共同宿主扩展是前置，不是假定 v0.2.0 已支持。
共同设计：[2026-11-30-consumer-main-host-design.md](https://github.com/lengzhao/pluginkit/blob/codex/pluginkit-host-profile/docs/superpowers/specs/2026-11-30-consumer-main-host-design.md)

## 目标、已选方案与不做事项

进程入口真正使用 app.Main(profile)，通过 bootstrap Launcher 保留旧 CLI，前台选择真实 main 图并调用 Runnable.Run。不是旧 main 函数套 WithInstance。保留 Runner.Run(context.Context,*build.Result)/Stop、注册/装配契约、命令、配置分层、日志和生命周期。
不改根包或 cap/* 公共契约，不迁移 LLM、工具、平台、Session 或 Runner 内部生命周期，不做热更新，不自动升级依赖应用/发布 AgentKit。
选过 A（typed adapter、保留旧进程宿主）但用户已选 B；也不直接替换成默认 standard CLI，那会丢失参数、Result 和配置处理。

## 具体组成与依赖方向

- cmd/agent/main.go：显式导入已有 plugins 并注册 startup kinds，调用 app.Main(startup.Profile())；不再解析业务参数、构建 Runner、处理信号或最终退出。
- startup：纯组合根，提供 HostProfile、内置 bootstrap/main 图与终态报告策略；不读配置、不构建 Runner。FrameworkPrefix/Signals 均 false，原 -h/--help 和 flag 解析交给 launcher。
- runtime/application/launcher：实现 launch.Launcher，接收 Invocation，按现有规则选择 config 子命令、-manager 或前台；构造惰性，只在 Execute 中解析、执行。
- runtime/command/config：迁出 cmd/agent/config.go 的 dump/describe/scaffold/validate，使用 ContinueOnError、显式 IO 和返回终态，保留每种帮助、退出码、输出位置和功能。它不启动 Runner。
- runtime/application/main：实现 pluginkit.Runnable 与具名 InvocationReceiver；New 仅保存启动配置，不读文件/运行 hooks；Run 调用原配置加载、Build 和 Runner Run/Stop。只用 config、agentkit 契约、build 等下层，不 import plugins、startup 或 cmd。
- plugins/app/main、plugins/app/launcher：只导出 kind 和注册适配（agentkit/app/main、agentkit/app/launcher），依原插件生成规范接入 plugins/all.go；runtime 不反向 import 聚合插件包，避免循环。
- config 保留现状；cmd/agent/startup_log.go 中可复用日志搬到运行编排，必要的宿主终态日志在 startup，不改变业务事件。

示意（bootstrap 图与业务 main 图是两个独立输入，不混在一个 YAML）：

    bootstrap:
      use: agentkit/app/launcher
      deps: {source: files}
    files: {use: pluginkit/source/file}

    # --app-config 指定的独立 main.yaml
    main:
      use: agentkit/app/main
      config:
        basePath: config.base.yaml
        overlayPaths: [config.yaml]

外部文件是可选选择的新入口；不存在文件时不自动寻找它。main.yaml 允许应用节点配置和显式依赖，不包含完整业务 Runner 图，实际业务 RootID 仍来自 LoadDocument（通常 runner.default）。不支持把 main 节点重命名并隐式猜测根。

## 参数与配置流程

1. Launcher 先按旧逻辑识别首参数 config；否则使用原 flag 语义，保留 -manager/-addr/-base/-config/-log-level 与双横线等价形式、环境日志默认以及参数停止规则。
2. help/参数错误在读取 --app-config、base、overlay 或构建业务实例前返回。使用 ContinueOnError 但显式映射 ErrHelp=0、其他 parse error=2，保持原 usage 输出/错误行为。
3. config 命令维持原参数集合，不给其套用新的 --app-config；-manager 保留原 Manager 选项、ValidateBuild 回调、未配置文件容错和现有服务器退出策略。显式 -manager 与 --app-config 组合拒绝（新组合无旧兼容承诺）。
4. 前台 --app-config 通过 Source.Load 与 configio.Decode 得到 main 图；未指定则 fresh 内置图。明确 Visit 标记后，仅将显式 -base、-config、-log-level 覆盖内置 main kind 的相应元数据，-config 的逗号拆分继续调用 SplitOverlayPaths，显式空串保留原含义。最终日志级别在原前台初始化位置设置。
5. RunMain 绑定本次 Invocation，主插件 Run 调 config.LoadDocument，不另写 merge/interpolation/prune。文档 RootID、ToGraph 和 build.Build[agentkit.Runner] 路径保持，得到的同一 Result 传给 Runner.Run；贡献收集、命令 wiring、AppInitializer 仍由 Runner 执行。

## 生命周期、信号与错误

应用 main 是启动层插件（不是内部业务 Runner），在 Run 开头、配置加载之前建立 signal.NotifyContext(scopeCtx,Interrupt,SIGTERM)，与旧前台的订阅步骤对应。局部信号 context 传入配置/Build/Runner，但不能反向取消父 main scope；这样保持原配置优先级以及 Stop 前冻结的业务结果，不被 WithRoot 的入口/返回取消观察抢先改写。只在本次前台主插件内订阅，Launcher 和 app 宿主不重复订阅。config/Manager/help 不执行这个 main，也不增加信号订阅；不启用 PluginKit 默认第二次信号策略。
主插件 Run 执行原次序：load -> logConfigLoaded -> build -> logRunnerBuilt -> runner starting 日志 -> Runner.Run(ctx,result) -> 立即冻结 runFailed=(runErr!=nil && ctx.Err()==nil) -> shutting-down 日志 -> Stop(独立 Background 3 秒) -> Stop 错误 warning -> stopped 日志 -> 返回冻结结果。
Runner.Stop 只在原先成功构造并完成 Run 返回的路径执行一次；保持旧 panic 行为，不借此扩大异常清理保证。主插件无 Stop 型 Close，内图不进入 WithRoot，所以不存在逐节点自动 Close 或重复 owner。
若 Stop 过程中才出现取消，不能把此前冻结的 runFailed 改成成功。主插件先用局部子 context 在原采样点冻结结果，前台命令在已知 main 操作边界提取项目终态，不依赖外层 scope 在清理后重新观察 context 来决定旧业务退出分类；外层取消/框架错误仍保留诊断，并用终态的冻结事实完成兼容映射，不能盲目忽略所有 OperationError。
load/build/run 的旧 fatal 阶段、stderr 的 error 行和 slog 终态内容分别保留；终态携带原 cause、阶段、是否已记录日志以及旧退出码，最终由 HostProfile.Finish 报告一次。config 失败代码 1/2、帮助和成功 0 按旧实现逐例锁定，不统一改成新 UsageError。

## 工作区、公共契约与验证

原工作区已有 LLM 和文档修改，必须保留；实施用独立 worktree，不能将这些差异放入迁移提交。新 application/startup 类型位于实现/组合层，不给 Runner 或 cap/* 增加 Result/IO/host 方法；如果确需改公共契约，按 AGENTS.md 另行说明必要性、兼容性、迁移和验证并取得具体批准。
原文档关于 PluginKit 只构造、不管理生命周期的描述要更新为“本项目内部 Runner 图仍使用裸 Build；外层 main 采用受管执行”，不能笼统宣称内图已迁移。
验证：官方 scripts/test.sh unit、integration；子进程比较原/新 help/命令/失败输出和退出码（仅正规化时间戳及临时路径）；真实插件图验证同一 Result、Runner.Stop 恰好一次/3 秒、Run 前/后/Stop 中取消、停止错误 warning、借用 IO 不被关闭、不读文件的 help、两次调用不串状态、外部 main 配置与 CLI 覆盖优先级。Linux 专属 sysint 仅在对应环境验证，不冒称 macOS 已验收。
成功标准：不经旧 main 控制流，cmd 真正调用共同 app.Main；真实 main 图由 RunMain 装配；CLI 与业务既有配置/生命周期对照通过；不提交 replace、不掺带其他本地工作，不自动合并或发布应用。
