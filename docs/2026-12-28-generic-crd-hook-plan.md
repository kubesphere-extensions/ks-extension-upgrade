# 通用 CRD hook 改动计划

日期：2026-12-28。状态：代码与本地测试已完成，镜像构建/运行及集成验证仍有缺口；未授权发布镜像或操作集群。

## 实施契约（2026-12-28）

本次授权覆盖下表代码、测试、Dockerfile、Makefile、workflow 及 README 的本地修改，不执行推送或发布。使用暂定镜像名 `kubesphere/ks-extension-upgrade-crds`，新镜像以 UID/GID 65534 运行。使用现有动态客户端，保持依赖文件及旧 KSE 路径不变。

归档限制固定为：根压缩输入 32 MiB、单文件 16 MiB、累计展开 64 MiB（含 tar 开销及每层打包依赖的压缩/展开量）、10,000 个条目及 8 层打包依赖（根包为第 0 层）。在 Helm 递归加载前预检，仍调用原 loader 保留其路径与 chart 校验。该限制不是进程 RSS 上限。

显式提供 status 或服务端 metadata（uid、resourceVersion、generation、creationTimestamp、deletionTimestamp、deletionGracePeriodSeconds、managedFields、selfLink、generateName）均拒绝，包括 null；不静默清理。YAML 重复字段拒绝，解析保留整数精度；文件支持以 `---` 分隔的 YAML/JSON 文档。按完整解析对象去重，不经 typed CRD 转换后比较。

以下保留规划阶段的依据、顺序与集成验证边界；原“本轮”指规划阶段，不撤销上述实施授权。

## 本地验证记录（2026-12-28）

- Go 1.24.0：新增 `pkg/crds` 与 `cmd/crd-upgrade` 测试通过；包括归档资源限制、多文档/精度/重复检查、本地 HTTP SSA 与等待、真实 main 子进程退出码。
- `GOTOOLCHAIN=go1.24.0 go test -timeout=90s ./...` 已执行但未全部通过。新增包与现有 whizard-monitoring hook 测试通过；原 downloader 的 `TestChartDownloaderDownload`、`TestFileDownloaderGet` 因缺少 `pkg/bin/redis-17.0.1.tgz` 失败，前者还出现 `https://charts.kubesphere.io/test/ks-core-0.6.12.tgz` 请求超时。没有改写旧测试或下载替代 fixture 来掩盖失败。
- `GOTOOLCHAIN=go1.24.0 go vet ./...` 通过；`make build-crds` 和 Linux ARM64 交叉构建通过，两个产物均为静态 ELF。
- 本地用户/挂载命名空间中，UID/GID 65534、移除 capabilities、只读 chart 挂载下的二进制冒烟通过：install 空 chart/upgrade 符号链接 chart 返回 0，非法 CRD/uninstall 返回 1。只读挂载写入检查得到 EROFS。此验证未使用 Kubernetes 或容器镜像。
- workflow YAML、内嵌 shell 语法、Dockerfile 默认 CMD/USER/跨架构参数和 Makefile 本地目标的 dry-run 检查通过；改动无空白错误。
- 未发现 Docker、Podman、Buildah 或 nerdctl，因此未构建或运行容器镜像。容器基础镜像、完整镜像构建、容器内只读根文件系统及 ARM64 实际运行仍待有容器运行时的环境验证。
- `go.mod`、`go.sum`、原 `main.go`、原 Dockerfile 和现有 KSE core/config/hooks 均无改动。未提交、推送、触发 CI、发布镜像或操作集群；Nexus PR、服务包及集成 e2e 未变更或验证。

## PR 审查记录（2026-12-28）

用户进一步授权检查改动、提交并创建 PR。代码推送仅限独立功能分支，不推送 main 或版本 tag，不执行镜像发布、集群操作或合并。

审查复现并修复了 FIFO 输入问题：原先在普通文件检查前阻塞于 open，现以非阻塞方式打开后检查文件类型。命令进程回归测试验证 FIFO 输入非零退出而非等待外部终止。等价数字表达、完整解析对象去重、SSA 请求选项、失败传播、就绪条件优先级以及 CI 分支触发范围也已复核。

前述“未提交、推送”为实施阶段结束时的状态；本节记录随后的 PR 提交授权。全仓旧测试的 fixture/远端依赖问题、容器镜像构建与集成验证缺口仍保留。

## 本轮范围与核对结果

本轮只读取源码、核对依赖实现并编写本计划；不修改生产代码、构建配置或工作流，不执行 Go 测试、镜像构建、集群操作、提交或发布。

当前工作区是 `kubesphere-extensions/ks-extension-upgrade`，分支为 `main`，HEAD 为 `ccddef4faaad2e77d7e46f176b4491be28089732`，同时标记为 `v0.3.3`。核对开始时工作区干净。检查仓库及当前目录的祖先目录，未发现适用的 `AGENTS.md` 或 `CLAUDE.md`；实施前仍应重新检查。当前只新增本仓库的这份未提交计划，不在 Nexus 仓库写入文件。

Nexus PR #549 已提供按 ServiceMetadata annotation 运行 init container 的机制，这是用户提供的接入前提，本轮没有独立复核该 PR、其测试结果或当前状态。本计划不追加 Nexus 生产实现变更。

## 目标与边界

增加供 Nexus 使用的独立通用 CRD hook 镜像。保留现有 KSE 扩展升级入口、tag 筛选、InstallPlan 操作及组件专用 hooks。复用仓库已有 Helm/Kubernetes 依赖，不调用绑定 KSE 的 `NewCoreHelper`，不改变现有镜像的默认行为，预计不改 `go.mod` 或 `go.sum`。

## 已核实的源码事实

- `pkg/core/core.go` 通过 `loadChart(CHART_PATH, "values.yaml")` 加载 chart，额外读取工作目录下的 values；启用配置依赖 chart values 或组件默认名单。根 chart 的通用 CRD 应用调用被注释，当前调用按 `extension`/`agent` dependency tag 筛选的路径，且未传播该调用返回的错误。
- `pkg/core/utils.go` 使用 `CRDObjects()` 收集 CRD，以 `FieldManager: "kubectl"`、`Force: true` 执行 Apply，没有等待 CRD Established。
- `Run` 在启用且为 extension 的路径读取 KSE InstallPlan；值合并还依赖 ExtensionVersion。根 `main.go` 对构造和执行错误仅记录日志，不返回非零退出码，`Run` 失败后仍可执行组件 hooks。
- `go.mod` 使用 Helm v3.17.2、Kubernetes v0.32.3。现有 Dockerfile、Makefile 和 workflow 只构建及发布原镜像；原镜像 USER 为 `65532:65532`，默认 CMD 带有 kubeconfig 参数。
- 现有 workflow 在 main push 和 `v*` tag push 时触发发布；tag 路径通过 buildx 发布 amd64/arm64，main 路径分开执行单平台构建与推送。

本地源码对应的固定版本链接：

- [core.go](https://github.com/kubesphere-extensions/ks-extension-upgrade/blob/ccddef4faaad2e77d7e46f176b4491be28089732/pkg/core/core.go)
- [utils.go](https://github.com/kubesphere-extensions/ks-extension-upgrade/blob/ccddef4faaad2e77d7e46f176b4491be28089732/pkg/core/utils.go)
- [main.go](https://github.com/kubesphere-extensions/ks-extension-upgrade/blob/ccddef4faaad2e77d7e46f176b4491be28089732/main.go)

依赖实现已按固定版本读取上游源码：

- Helm v3.17.2 的 [CRDObjects](https://github.com/helm/helm/blob/v3.17.2/pkg/chart/chart.go) 递归遍历已加载依赖，收集 `crds/` 下的 YAML/YML/JSON 文件，并保留带 chart 路径的来源。
- [LoadFiles](https://github.com/helm/helm/blob/v3.17.2/pkg/chart/loader/load.go) 加载展开和打包子 chart，不要求存在 `values.yaml`；若包内存在该文件，仍会解析并可能因非法 YAML 失败。它不负责下载缺失依赖。
- [LoadArchiveFiles](https://github.com/helm/helm/blob/v3.17.2/pkg/chart/loader/archive.go) 有归档路径检查，但该实现没有显式的单文件或累计解压大小上限。不能把“沿用 Helm loader”表述为已具备解压大小保护；超时也不等于内存用量限制。

## 拟采用设计

### 1. 独立入口与输入契约

新增 `cmd/crd-upgrade/main.go` 和 `pkg/crds/upgrade.go`。新镜像默认命令直接执行该二进制，不依赖 shell，不修改已有根 `main.go`。

| 输入 | 拟定行为 |
| --- | --- |
| `CHART_PATH` | 必填，指向 ConfigMap 挂载的本地原始 chart `.tgz` 文件；只读加载，不使用现有 downloader，不下载远端 chart 或缺失依赖 |
| `HOOK_ACTION` | 必填，仅接受 `install`/`upgrade`；缺失、未知值和 `uninstall` 均在写入前失败 |
| `RELEASE_NAME` | 可选，只用于日志 |
| `--timeout` | 拟定默认 `5m`，必须为正且可解析；为 apply 和就绪等待设置统一 deadline，不给每个 CRD 重置预算 |

总超时从执行入口建立并贯穿后续可取消操作，至少有界覆盖所有 API 写入和轮询；不能声称 Helm 的同步归档加载本身支持 context 中断，也不能声称 Nexus 的 Helm timeout 已自动传入。

不要求工作目录中的 `values.yaml`、`global.upgradeConfig`、InstallPlan 或 ExtensionVersion 存在，不执行组件 hooks。包内自带 values 的解析行为沿用 Helm loader。

先验证输入并加载、预校验整包；若没有 CRD，直接返回 0，不读取集群配置或发出 Kubernetes 请求。有 CRD 时使用 ServiceAccount 的 in-cluster 配置，使用固定 CRD GVR，避免依赖 KSE 资源或额外 discovery 权限。连接配置、apply 或等待错误均非零退出。

### 2. 收集与整包预校验

使用 Helm archive loader 和 `CRDObjects()` 收集根 chart 及递归依赖中的 `crds/`，覆盖归档内的展开、打包及嵌套子 chart。不按 extension/agent tag 或 values condition 筛选，因而包括已打包但被 values 禁用的依赖；这是通用入口需要明确记录的行为。根输入目录支持不在初版范围内。

只读取挂载的 chart，不在 `/charts` 解包、生成 values 或写临时文件。保留 Helm 的归档路径校验。归档解压资源限制作为实施前必须明确的契约：单文件、累计展开量及嵌套依赖如何计量、阈值和测试需要补充设计，不能用外层压缩包大小检查代替。未明确前不宣称该项风险已解决，也不借此升级依赖。

逐文件解析多文档 YAML/JSON，跳过空文档；只接受对象类型且 `apiVersion=apiextensions.k8s.io/v1`、`kind=CustomResourceDefinition` 的文档。不接受 List、其他资源或旧版 CRD。检查 `metadata.name` 非空且符合 CRD 名称要求，拒绝带 namespace 的 CRD。完成所有文档的解析、类型和名称预校验后才允许写入。

按 `metadata.name` 去重：比较保留完整字段的解析后对象，忽略 YAML 排版、注释和 map key 顺序，保留数组顺序，不通过有损的 typed 转换丢弃未知字段后再判等。相同对象只应用一次；同名对象内容不同则报告双方 chart/文件来源及文档序号并失败。按名称排序处理，使日志与部分失败顺序可预测。

本地预校验不等同于 Kubernetes 完整 schema、兼容性或准入校验；这些仍由 API server 执行，可能在后续 apply 中失败。没有 CRD 的合法 chart 成功；损坏归档、缺少必要 chart 元数据等加载错误不能作为空 chart 成功处理。

### 3. Apply 与 Established 等待

使用 server-side apply，独立 field manager 为 `ks-extension-upgrade-crds`。初版不强制覆盖字段归属冲突，不 prune、不 delete/recreate，不自动修改 `status.storedVersions`。请求不主动提交 status；实现时应明确输入中服务端生成的 metadata/status 的拒绝或清理策略，并据此定义去重行为，避免静默丢失声明字段。

按稳定顺序串行 apply，任何权限不足、字段冲突或 schema 校验错误立即失败，日志带 CRD 名称、来源及阶段。所有 PATCH 成功后，使用同一 deadline 轮询本次 CRD：

- `NamesAccepted=False` 立即失败，日志包含 reason/message；优先于 Established 判断。
- `Established=True` 视为该 CRD 已就绪。
- 其他未就绪状态继续等待，直至全部就绪或统一超时；GET API 错误明确传播。

等待不以一次 PATCH 成功代替。更新前已 Established 的 CRD 不保证因 schema 更新而重置 Established；此检查不承诺转换 webhook 可用、storedVersions 迁移完成或所有客户端缓存同步。

最小集群范围 RBAC 为 `apiextensions.k8s.io/customresourcedefinitions` 的 `patch` 与 `get`；使用轮询而非 watch/list。实际准入策略也可能拒绝请求。README 给出权限示例，当前不安装或调整任何集群 RBAC。

成功返回 0；配置、解析、连接、apply、等待失败均非零。操作不是事务，后续失败不回滚已成功的 CRD 写入。init container 成功后 Helm 主容器才能启动；最终失败时主容器不启动，但 Job/Pod 可能按其策略重试，不能声称失败只执行一次。

### 4. 构建与接入

新增 `Dockerfile.crds`，沿用仓库构建/运行基础镜像，新二进制可执行，默认 CMD 直接指向它，不带 kubeconfig 参数，拟设 `USER 65534:65534`。验证 Nexus 强制 UID 65534 时的执行和只读 chart 文件访问。原 Dockerfile、默认入口保持不变。

暂定镜像名 `kubesphere/ks-extension-upgrade-crds:<version>`；实施前确认命名和仓库发布权限。Makefile 增加独立二进制、本地镜像和多架构镜像目标，明确区分本地构建与推送目标。

现有 build-image workflow 增加新镜像的 amd64/arm64 构建发布，保留原镜像流程。CI/发布配置修改需要明确的实施范围授权；现有 workflow 会在 push 时发布，所以本地完成配置修改不代表已获推送分支、推送 tag 或触发发布的授权。

服务包后续在 `servicemetadata.yaml` 设置 `executor-hook-image.kubesphere.io` 或其 `/install`、`/upgrade` annotation 指向新镜像。不得为仅支持 install/upgrade 的入口配置 uninstall 专用 annotation；若使用通用 annotation，须确认 Nexus 卸载路径不会调用该入口，否则使用 action 专用 annotation。具体优先级及卸载行为留待接入时核对 #549。

服务 chart 的 CRD 继续留在 `crds/`，不移入 templates。具体服务包修改不在本轮范围内；另行授权接入。

## 拟实施文件清单

以下均为未来实施范围，本轮只新增本计划文件。

| 文件 | 拟改动 |
| --- | --- |
| `cmd/crd-upgrade/main.go` | 环境与参数、统一超时、退出码 |
| `cmd/crd-upgrade/main_test.go` | 输入、action、失败退出及无 CRD 成功 |
| `pkg/crds/upgrade.go` | 只读加载、收集、预校验、去重、SSA、等待 |
| `pkg/crds/upgrade_test.go` | 归档、多文档、重复、HTTP API 行为与失败传播 |
| `Dockerfile.crds` | 专用镜像默认入口与 UID 65534 |
| `Makefile` | 独立二进制与镜像目标 |
| `.github/workflows/build-image.yml` | 保留原镜像，新增专用镜像多架构构建发布 |
| `README.md` | KSE/Nexus 入口区别、输入、RBAC、接入和失败语义 |

预计复用现有依赖；新增 fixture 如不能内嵌于测试文件，须在实施前补充精确清单。旧 KSE 入口、组件 hooks 和 Nexus API/Controller 不在拟改动清单中。

## 实施前待确认的契约

- 独立入口及全依赖 CRD 收集语义、不强制 SSA 冲突策略、统一超时及空 CRD 无集群访问行为。
- 归档解压量与嵌套依赖限制的具体设计、阈值和验证方式。
- 输入携带 status/服务端 metadata 时的处理及去重语义。
- 镜像命名、UID 65534、CI 配置修改范围与发布权限；授权代码实施不等于授权发布。
- 实施时重新核对工作区、规则文件和维护者授权，并固定精确文件清单。

## 实施顺序与后续验证（本轮不执行）

- [ ] 确认上述契约并记录实施授权。
- [ ] 实施收集与预校验：根 CRD、展开/打包/嵌套依赖、多文档 YAML/JSON、空文档、无 CRD、非法文档、名称错误、相同/冲突重复、损坏及非法路径归档，以及议定的资源限制。
- [ ] 实施 SSA 与等待：本地 HTTP 服务检查 PATCH apply Content-Type、field manager 和不强制策略，覆盖 403/409/422、部分 apply 失败、GET 错误、Established 延迟、NamesAccepted 失败及统一超时。无需创建集群。
- [ ] 实施命令入口：验证 action 缺失/未知/uninstall、CHART_PATH 缺失、非法 chart、API 错误均非零；无 CRD 返回 0，不读取 in-cluster 凭据，不要求外部 values 文件。
- [ ] 增加镜像与文档；仅本地验证默认命令、UID 65534、只读 `/charts` 及多架构配置，不推送镜像。
- [ ] 在目标仓库执行 `go test ./...`、`go vet ./...`、`go build ./cmd/crd-upgrade` 和 `git diff --check`；保留现有 KSE 测试作为回归验证，不以新增用例代替。
- [ ] 按实施时适用项目规则完成审阅并准备 PR 及发布说明；创建/推送 PR 的范围按届时授权执行。不无故重跑或改动 Nexus Controller 及 #549 规格测试。
- [ ] 镜像发布及服务包接入获授权后，在已有非生产环境验证新增/更新 CRD → Established → Helm 启动、失败时 Helm 不启动、卸载保留 CRD。当前不创建测试集群或执行 e2e，未获得证据前保留集成验证缺口。

## 风险与停止条件

实施后将具有集群范围 CRD schema 写入能力，需要维护者确认影响及范围。发现版本迁移、转换 webhook 启动依赖或 schema 不兼容时停止，不自动降级、强制覆盖或删除重建。需要修改旧 KSE 路径、引入依赖、修改 Nexus API/Controller 或突破文件范围时，先更新方案并补充授权。

读取生产凭据、操作生产、创建测试集群、推送镜像、触发发布、推送代码或 tag、合并 PR 均不在本轮授权内。源码核对和本计划不构成测试通过或集成可用的证明。
