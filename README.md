# KubeSphere Extension Upgrade

通用的 KubeSphere Extension 升级 Hook, 主要解决 **Extension 安装及升级时无法更新 CRD 问题**。当前支持以下特性：

- 支持扩展组件安装及升级时强制更新 CRD
- 扩展组件自定义支持
    - `whizard-monitoring` 从 1.1.x(1.0.x) 平滑升级至 1.2.x, 若启用旧版 Whizard 可观测中心，会将 whizard 剥离，并创建新扩展 `whizard-monitoring-pro`


### Quick start

> 版本要求： KSE >= v4.2.0, ks-extension-upgrade >= v0.3.0;

Extension 允许注入特定 Annotation， 在扩展安装及升级前执行自定义操作，其配置方式为镜像地址。 当您按照如下方式启用时, 在扩展部署阶段， `ks-extension-upgrade` 将作为 `helm-install(upgrade)-extension` Job 的 InitContainer 镜像，在扩展安装和升级之前, 执行强制更新 CRD 等操作，即扩展的 `pre-install(pre-upgrade) hook`.

#### 1. 修改配置，启用该扩展升级开关

修改 [defaultConfig](./pkg/config/config.go)，启用该扩展升级开关（参见 [PR](https://github.com/kubesphere-extensions/ks-extension-upgrade/pull/4) 实现）。另外也支持在扩展组件配置 *(values.yaml)* 中增加 `global.upgradeConfig.enabled` 配置项，来启用该特性。

```yaml
global:
  upgradeConfig:
    enabled: true
    installCrds: true
    upgradeCrds: true
    # mergeValues: false
    # failurePolicy: 0
    # dynamicOptions:
    #   key: value
```


#### 2. 为扩展组件增加特定 Annotations 

可在扩展的 extension.yaml 中注入如下 annotations，启用该特性。  

```
apiVersion: v2
name: whizard-monitoring
version: 1.2.0
displayName:
  zh: WizTelemetry 监控
  en: WizTelemetry Monitoring
annotations:
  executor-hook-image.kubesphere.io/install: kubesphere/ks-extension-upgrade:v0.3.0
  executor-hook-image.kubesphere.io/upgrade: kubesphere/ks-extension-upgrade:v0.3.0
```

### Issues

- 升级时配置合并是完全基于 [chartutil.MergeValues 函数](https://pkg.go.dev/helm.sh/helm/v3@v3.17.2/pkg/chartutil#MergeValues)， 实际部署时参数合并会更加复杂，请做好完备测试。

### 独立通用 CRD hook（Nexus）

`cmd/crd-upgrade` 是独立入口，拟发布镜像为
`kubesphere/ks-extension-upgrade-crds:<version>`。构建配置的增加不表示该镜像已经发布。
现有 `ks-extension-upgrade` 镜像继续使用上述 KSE 配置、tag 筛选、InstallPlan 和组件 hooks；
新入口只处理静态 CRD，不调用这些 KSE 逻辑。

| 输入 | 行为 |
| --- | --- |
| `CHART_PATH` | 必填，本地挂载的 chart `.tgz` 文件路径，不接受目录或远端 URL |
| `HOOK_ACTION` | 必填，支持 `install`、`upgrade`；其他值（含 `uninstall`）非零退出且不写入 |
| `RELEASE_NAME` | 可选，仅用于日志 |
| `--timeout=5m` | 必须为正的 duration；所有 apply 和就绪等待共用一个 deadline |

不读取工作目录中的 values 文件，不要求 `global.upgradeConfig`、InstallPlan 或 ExtensionVersion。
Helm loader 仍会解析包内存在的 `values.yaml`，其格式错误会导致失败。
无 CRD 的合法 chart 直接返回 0，不要求 Kubernetes 配置。
有 CRD 时仅使用 ServiceAccount 的 in-cluster 配置，不读取本机 kubeconfig。
超时由新入口设置，不能假定 Nexus 自动传入了 Helm timeout；同步 Helm 加载不保证能被 context 立即中断。

入口只读加载原始归档，不向 `/charts` 或工作目录写文件，不下载缺失依赖。
收集根 chart 和所有已打包的递归依赖中 `crds/` 下的 `.yaml`、`.yml`、`.json`，
包括被 values condition 禁用的依赖，不按 extension/agent tag 过滤。
支持文件内以 `---` 分隔的多文档 YAML/JSON，空文档跳过；不渲染 templates。

整包解析、类型和名称检查完成后才连接集群。仅接受 `apiextensions.k8s.io/v1` 的
`CustomResourceDefinition`，拒绝其他资源、List、旧版 CRD、重复 YAML 字段、非空 namespace，
以及任何显式 `status` 或服务端生成的 metadata 字段（即使值为 null）：
`uid`、`resourceVersion`、`generation`、`creationTimestamp`、`deletionTimestamp`、
`deletionGracePeriodSeconds`、`managedFields`、`selfLink`、`generateName`。
从集群导出的 CRD 须先清理这些字段，再打包为声明式 chart 源码。
同名同内容的解析后对象只应用一次；同名不同内容报出双方来源并失败。
本地检查不替代 API server 的完整 schema、准入和兼容性校验。

加载保留 Helm 的归档路径校验，并在 Helm 递归加载前检查固定资源限制：

- 根压缩文件最多 32 MiB，任一 tar 文件条目最多 16 MiB。
- 所有归档累计展开量最多 64 MiB，包含 tar 头、padding、父包中的打包依赖字节及依赖自身的展开量。
- 累计最多 10,000 个 tar 条目；根包为第 0 层，打包依赖最多嵌套 8 层。

这些是归档输入限制，不是进程 RSS 上限；YAML 解码和 Helm 对象还会占用内存。
需要更大 chart 时先评估并调整限制，入口没有跳过限制的参数。

CRD 按名称排序，使用 server-side apply，field manager 为 `ks-extension-upgrade-crds`，
不设置强制覆盖。字段归属冲突、403、schema 校验等错误直接失败；不 prune、
不删除重建、不修改 `status.storedVersions`。所有 PATCH 完成后，逐个轮询本次 CRD，
等待 `Established=True`；`NamesAccepted=False` 优先判为失败，记录 reason/message。
GET 错误或总超时也导致非零退出。最小 ClusterRole 如下，需另行绑定到执行 Job 的 ServiceAccount：

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: ks-extension-upgrade-crds
rules:
  - apiGroups: [apiextensions.k8s.io]
    resources: [customresourcedefinitions]
    verbs: [get, patch]
```

CRD 是集群范围资源，该权限须由维护者评估和配置。客户端不需要 list/watch、KSE 资源或 discovery 权限。
处理不是事务，后续失败不会回滚已完成的写入。init container 成功后 Helm 主容器才能启动；
失败时主容器不启动，但 Job/Pod 策略可能重试 hook。
对于已 Established 的 CRD，检查不保证转换 webhook 已就绪、storedVersions 迁移完成或所有客户端缓存同步。
转换 webhook 启动依赖、版本迁移及不兼容 schema 需单独处理。

Nexus 服务包可在 `servicemetadata.yaml` 配置 action 专用 annotation（版本为占位符）：

```yaml
annotations:
  executor-hook-image.kubesphere.io/install: kubesphere/ks-extension-upgrade-crds:<version>
  executor-hook-image.kubesphere.io/upgrade: kubesphere/ks-extension-upgrade-crds:<version>
```

CRD 继续保留在服务 chart 的 `crds/`，不移入 templates；服务包修改另行安排。
优先使用上述 install/upgrade annotation，避免在卸载时调用仅支持这两个 action 的二进制。
使用通用 `executor-hook-image.kubesphere.io` annotation 前须核对 Nexus 的卸载调用及优先级。
镜像默认以 `65534:65534` 运行，命令为 `/crd-upgrade`，不依赖 shell。
ConfigMap 挂载和父目录须允许 UID 65534 读取/遍历，支持只读 `/charts` 和只读容器根文件系统。

本地构建与检查：

```sh
make build-crds
go test ./...
go vet ./...
make TAG=dev docker-build-crds
# 多架构导出到 bin/ks-extension-upgrade-crds.tar，不推送：
make TAG=dev docker-buildx-multi-arch-crds
# 有 Docker 时以只读挂载运行无 CRD chart，验证非 root 入口：
docker run --rm --network=none --read-only --user 65534:65534 \
  -v /absolute/path/to/charts:/charts:ro \
  -e HOOK_ACTION=install -e CHART_PATH=/charts/empty.tgz \
  kubesphere/ks-extension-upgrade-crds:dev
```

新增单元测试生成归档并访问本地 HTTP 测试服务，无需 Kubernetes 集群。
仓库旧的 downloader 测试还依赖远端 chart 仓库和 `pkg/bin/redis-17.0.1.tgz` fixture；
这些前置条件缺失会使全仓测试失败，不能用新入口单测代替该回归结果。

发布目标 `docker-push-crds`、`docker-buildx-multi-arch-crds-push` 会推送镜像，须在获授权后执行。
现有 workflow 在 main 或 `v*` tag push 时会发布原镜像和新 CRD 镜像（新镜像为 amd64/arm64）。
提交配置不代表获准触发发布。接入服务包后的“CRD → Established → Helm 启动”、
错误阻断及卸载保留 CRD 仍需在获授权的已有非生产环境中验证。
