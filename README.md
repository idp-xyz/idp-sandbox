# idp-sandbox

IDP TELOS 的 Agent 执行沙箱：一个 MCP 服务器，让 Agent 在隔离的容器里运行自己写的代码（Python、Shell），并在配额受限的工作区里读写文件。它放在 idp-mcp 网关后面作为上游：认证、授权、参数校验和调用审计都是网关的事，idp-host 不需要任何改动（HOST 的设计就是"工具都经网关"）。设计与取舍见 [`docs/adr/ADR-0001-sandbox-design.md`](docs/adr/ADR-0001-sandbox-design.md)。

状态：**M1 完成并实测**。

## 隔离

每次运行是一个全新的容器：

| 约束 | 做法 |
|---|---|
| 网络 | 默认无（`NetworkMode none`，只有回环）。运维配置了 `idp-sandbox-egress` 时可选 `network: egress`：运行得到自己的内部网络，只连着按主机名白名单放行的代理（拒绝回环、私网、云元数据，防 DNS 重绑定），见 ADR D13。白名单可以按租户分：服务给每次运行签一个说明调用者租户的代理凭据，代理按它选名单（`IDP_SANDBOX_EGRESS_KEY_FILE`、`IDP_EGRESS_KEY_FILE`、`IDP_EGRESS_TENANTS_FILE`，ADR D21）。Kubernetes 后端上是同一个代理：`deploy/kubernetes-egress` 部署它，要网络的运行的 Pod 多一个标签，两条 NetworkPolicy 只放它到代理（ADR D22） |
| 文件系统 | 根文件系统只读；`/tmp` 与工作区是有大小上限的 tmpfs（内核执行配额） |
| 权限 | 用户 65534；丢弃全部 capabilities；`no-new-privileges`；默认 seccomp；非特权；私有 IPC；`init` |
| 资源 | 内存（含交换）、CPU、进程数、`nofile`、`fsize`、单次运行时间、输出大小（超限即终止并标记截断） |
| 镜像 | 由运维配置，调用方不能指定 |
| 会话 | 工作区属于创建它的调用者（网关转发的 tenant + subject；别人拿着 id 也只会得到"不存在"）；每个调用者最多 8 个；id 另外是 128 位随机数；一次只能跑一个命令；空闲 30 分钟、存活 4 小时后删除；总数有上限 |
| 后端 | `IDP_SANDBOX_RUNTIME=runsc`（gVisor）或 `kata` 换成更强的隔离，其余不变 |

## 工具

`sandbox_create`、`sandbox_run`（`python`、`shell`，运维配置了 office 镜像时还有 `office`：带 [OfficeCLI](https://github.com/iOfficeAI/OfficeCLI) 的 shell，读写 Word / Excel / PowerPoint，ADR-0001 D14；镜像里另装了 `sheetmap` 与 `sheetcheck`，但没有向模型宣布（D23：实测没有减少步数）；还能读 PDF（`pdftext`）、把 Markdown 排成带中文字体的 PDF（`md2pdf`），D17）；还有把文档转成带定位标记的 Markdown 的 `ooxml2md`（Word / PowerPoint / Excel）与 `pdftext --markdown`（PDF），D25，给知识库摄入用、`sandbox_write_file`、`sandbox_read_file`、`sandbox_list_files`、`sandbox_delete`；运维配置了 Workspace 的文件端点时还有 `sandbox_import_file`、`sandbox_export_file`：把成员附上的文件拷进工作区、把做好的文件交给成员，字节不经过模型（ADR-0001 D15）。经网关时名字带上目标名前缀（`sandbox__sandbox_run`）。

**`document_export`（D26–D30，默认关）。** 设了 `IDP_SANDBOX_DOCUMENT_EXPORT=1`（并有 `IDP_SANDBOX_FILES_URL` 与 office 镜像）才多出这个工具：把模型写的 Markdown 一次做成 PDF（或清理过的 `.md` 文件）交给成员。`{markdown, target, name, format?}`（`markdown` 与 `name` 都声明 `format: idp-member-text`，HOST 的护栏会检查）；它在导出专用的临时工作区里跑一条固定的命令 `md2pdf --export /work/in.md /work/out.pdf`（`format: md` 是 `md2pdf --export-md`，同一个清理器）（无网络，模型的文字不进命令行），经与 `sandbox_export_file` 相同的路径交付，然后删工作区。图片是占位文字，链接只认 http、https、mailto，HTML 去掉，至多 50 页与 256 KiB。导出的工作区在单独的池里（`IDP_SANDBOX_MAX_EXPORTS`，默认 4），不占成员的 8 个名额；每个成员每分钟至多 6 次（`IDP_SANDBOX_EXPORTS_PER_MINUTE`）。失败都带 `errorCode`（所有工具的"忙"与"容量"拒绝也带：`busy`、`capacity`、`rate_limited`，文字不变，D31）。字体只有 Noto Sans SC：没有阿拉伯文、希伯来文和 emoji，不处理双向文字；不做 Word。启用会改变工具目录，网关要重新发现、评审、发布（见运维手册第 1 节）。

运维手册：[`docs/RUNBOOK.md`](docs/RUNBOOK.md)（接入、后端、配置、故障排查、安全边界）。

## 知识库摄入实例（D25）

知识库的摄入（idp-cmi，KB3）用**另一个 idp-sandbox 实例**：同一份代码与办公镜像，另配限额，文件端点指向 idp-cmi 的内部文件接口，在网关上登记为另一个上游。它在办公镜像里用两个转换器，把 Word、PowerPoint、Excel、PDF 的原件转成 Markdown，标记格式见平台仓库的 `docs/adr/kb3-converter-format.md`：

```
ooxml2md IN.docx|IN.pptx|IN.xlsx -o OUT.md      # <!-- page: N -->（显式分页符）、<!-- slide: N -->、<!-- table: N rows x M cols -->、<!-- sheet: NAME range: A1:F100 -->
pdftext  IN.pdf --markdown OUT.md               # <!-- page: N -->，没有文字的页另有 <!-- no-text: page N ... -->，不受 12 秒与 12000 字节的限制
```

退出码（两个命令一样）：`0` 写出了非空的结果（Excel 被截断也是 0，看 `<!-- truncated: ... -->`）；`1` 其它错误；`2` 用法；`3` 不支持（旧格式、带宏、加密、要密码）；`4` 文件损坏；`5` 超限（输出、嵌套、内存）；`6` 没有任何正文（扫描件）。失败不留 `OUT.md`。Excel 流式读取，每个工作表至多 1 万个非空行、200 列。

**摄入实例的配置**（这些都是已有的环境变量，不改代码；数字来自 ADR D25 的实测）：

| 项 | 值 | 为什么 |
|---|---|---|
| `IDP_SANDBOX_TRANSFER_MB` | 50 | 与 CMI 的上传上限一致 |
| `IDP_SANDBOX_WORKSPACE_MB` | 至少 160 | 50 MiB 的原件 + 至多 64 MiB 的结果 + 余量 |
| `IDP_SANDBOX_TIMEOUT_S` | 300 | 实测最慢的是 100 万行的表，27 秒；扫描密集的大 PDF 另算。网关的 `IDP_CALL_TIMEOUT` 要大于它（网关默认 60 秒，会把长运行记成 `UNKNOWN`），所以摄入走专用网关 |
| `IDP_SANDBOX_MEMORY_MB` | 512 | 转换器实测最多 83 MB（含 24 MiB 的图片型 PDF）；服务进程另需约 110 MiB 乘并发数（文件在内存里过一遍），所以服务容器至少 1 GiB |
| `IDP_SANDBOX_MAX_CONCURRENT` | 8（按机器定） | 超出的调用立即被拒，CMI 自己排队重试 |
| `IDP_SANDBOX_MAX_PER_CALLER` | 至少等于并发数（建议 16），`IDP_SANDBOX_MAX_WORKSPACES` 不小于它 | 摄入只有一个工作负载身份，所有工作区都算在这一个调用者名下；默认的 8 在并发 8 加一个正在删除的工作区时就会拒绝 |
| `IDP_SANDBOX_IDLE_MIN` | 5 | CMI 每次做完 `sandbox_delete`，这是兜底 |
| `IDP_SANDBOX_OWNER` | 自己的值（如 `ingest`） | 启动清扫只碰同一标签的对象；与成员的实例不同才不会互相清扫 |
| `IDP_SANDBOX_FILES_URL` | CMI 的内部文件端点 | 一个实例一个文件端点 |
| Kubernetes：`IDP_SANDBOX_NAMESPACE` | 自己的运行命名空间，`ResourceQuota` 的 `configmaps` 至少 60 | 50 MiB 切成 53 块 ConfigMap；默认的 48 放不下（`deploy/kubernetes/runs-limits.yaml`）。`LimitRange` 的容器内存上限 1 Gi 够用 |

**沙箱不验票据的签名。** `sandbox_import_file` / `sandbox_export_file` 只看票据里的 `tenant_id`、`sub`、`kind`，与调用者比对后把整张票原样交给文件端点；签名、受众、有效期、一次性都要文件端点（CMI）自己验。这是现有的行为（D15），摄入实例照旧，不是本期改的。

**改了 `language: office` 的说明**：`ooxml2md` 与 `pdftext --markdown` 写进了说明，所以 `sandbox_run` 的 schema 变了。网关钉住的是发现时的目录：已经在运行的部署，升级沙箱后要在网关**重新发现、重新评审、重新发布**（见 `docs/RUNBOOK.md`）；不做，网关的漂移检查会拒绝这些调用。

## 使用

```bash
make test               # gofmt、vet、单元测试（-race）
make test-integration   # 真实 Docker：网络、出口代理、fork 炸弹、内存炸弹、死循环、输出洪水、磁盘写满、符号链接、工作区互相隔离
bash tests/kind/smoke.sh # Kubernetes 后端在真实 kind 集群上（CI 的 kubernetes 任务）
bash tests/kind/egress.sh # 同一个集群上的出口：按租户、只经代理、启动时自检（ADR D22）
bash deploy/e2e.sh      # 经真实的 idp-mcp 网关：注册、评审、授权、发布，再只经网关使用沙箱（需要并排的 idp-mcp）
bash deploy/build.sh    # 镜像（scratch）
```

CI、`make images` 与 `deploy/e2e.sh` 里的第三方镜像（python、alpine、PostgreSQL、trivy、docker:dind）先由 `deploy/pull-image.sh` 显式拉取并重试（最多 5 次，间隔 15、30、60、120 秒；本机已有则跳过），因为公共 registry 对匿名拉取按来源地址限流，而 CI 的 runner 与许多项目共用地址。

运行：`IDP_SANDBOX_LISTEN=127.0.0.1:8570 ./bin/idp-sandbox`（配置项见 `cmd/idp-sandbox/main.go` 文件头）。绑定非回环地址必须设置 `IDP_SANDBOX_PRIVATE_NETWORK=true`：服务器自己没有认证，只有网关能到达它。

## Kubernetes 后端

`IDP_SANDBOX_BACKEND=kubernetes`：同一套隔离模型，只用 Kubernetes REST API（标准库 net/http，集群内用服务账号令牌与 CA；没有 exec / websocket，只用 Job、PVC、ConfigMap 和 Pod 日志）。实现在 `internal/kube`，清单在 `deploy/kubernetes`（kustomize）。

| 对象 | 做法 |
|---|---|
| 工作区 | PVC（`ReadWriteOnce`，大小 = 工作区配额，可选 `IDP_SANDBOX_STORAGE_CLASS`），标签 `idp.sandbox=<owner>` |
| 运行 | 一个 Job（`backoffLimit 0`，`activeDeadlineSeconds` = 超时 + 30 s 宽限）；Pod：用户 65534、`runAsNonRoot`、`allowPrivilegeEscalation false`、只读根、丢弃全部 capabilities、seccomp `RuntimeDefault`、不挂服务账号令牌、不用宿主命名空间、内存与 CPU 的 requests = limits、`/tmp` 是内存型 emptyDir（`sizeLimit` = 配额）；可选 `IDP_SANDBOX_RUNTIME_CLASS`（gVisor / Kata） |
| 无网络 | `idp-sandbox-runs` 命名空间里默认拒绝入站与出站，并对标签 `idp.sandbox/role in (run, file)` 的 Pod 明确全拒（NetworkPolicy，需要 CNI 执行它）。服务启动时自己验一次（D20）：起一个与运行同标签的 Pod 去连 API 服务器，连得上就拒绝启动（`IDP_SANDBOX_NETWORK_CHECK=warn` 或 `off` 可放行） |
| 成员的文件 | 任意内容、至多 `IDP_SANDBOX_TRANSFER_MB`（D19）。进：切成每个约 1 MB 的 ConfigMap，用一个 projected 卷挂给一个 Job 拼起来。出：一个 Job 报大小与 SHA-256，再由几个 Job 各把 3 MiB 以 base64 打进日志（日志是文本，原样搬二进制会坏），拼回后核对 SHA-256。不需要新的 RBAC 权限 |
| 代码与文件 | 不能 exec：字节放进 ConfigMap（`binaryData.data`，上限 1 MiB），挂到 `/in`，由一个短 `file` Job 复制到 `/work`；读与列目录是同一类 Job，脚本与 Docker 后端相同（拒绝符号链接，退出码 44 / 45） |
| 结果 | 轮询 Job 状态；stdout 与 stderr 合并在 Pod 日志里，所以命令被包一层，stderr 写到文件，再在每次运行随机的标记之后打印；退出码、`OOMKilled` 取自容器的终止状态，`DeadlineExceeded` 或超过运行时钟即 `TimedOut`；Job、Pod、ConfigMap 总是被删除（含取消与出错） |
| 命名空间 | 服务在 `idp-sandbox`，运行在 `idp-sandbox-runs`（都强制 `restricted`）；服务账号只在运行命名空间有一个 Role：Job / ConfigMap / PVC 的 get、list、create、delete，Pod 的 get、list、delete，Pod 日志的 get；ResourceQuota 与 LimitRange 限制 Pod、CPU、内存、PVC 数量与容量 |

环境变量：`IDP_SANDBOX_NAMESPACE`（默认 Pod 自己的命名空间，否则 `idp-sandbox`）、`IDP_SANDBOX_STORAGE_CLASS`、`IDP_SANDBOX_RUNTIME_CLASS`、`IDP_SANDBOX_OWNER`；测试或集群外用 `IDP_SANDBOX_KUBE_API`、`IDP_SANDBOX_KUBE_TOKEN` / `_TOKEN_FILE`、`IDP_SANDBOX_KUBE_CA_FILE`。

与 Docker 后端的差别：进程数上限（`Pids`）在 Pod 上无法设置，由节点的 kubelet（`podPidsLimit`）或 gVisor 承担；每次文件操作是一个 Pod（秒级延迟）；超时被杀时 stderr 拿不到（容器整体被杀，标记没打印）；`/tmp` 没有 `noexec`；部署必须单副本（`Recreate`），因为启动清扫会删除同一 owner 的全部对象。网关与注册服务的 NetworkPolicy 出站已放行 8570（idp-mcp 的清单，命名空间带 `idp-mcp/mcp-upstream` 标签）。**已在真实集群上验证**：CI 的 `kubernetes` 任务在 kind（Calico）上应用 `deploy/kubernetes`，经端口转发跑 `tests/kind/check.py`：工具、运行 Pod 的加固字段、无网络（外网、API 服务器、沙箱服务都连不上）、内存炸弹、死循环、输出上限、`/tmp` 配额、调用者隔离、清理，全部通过。注意 kind 默认的 kindnet 在 CI 里**没有**拦住出站（run Pod 连上了外网），所以那个任务换成 Calico；你的集群必须有执行 NetworkPolicy 的 CNI，否则"无网络"不成立。`go test ./tests/deploy/` 另外检查清单自身的一致性。

## 必读的限制

- **容器共享宿主内核**。默认的 runc 加固挡不住内核漏洞；对不可信代码的生产部署应使用 gVisor 或 Kata。**gVisor 已在 Kubernetes 后端上实测**（kind 节点里装 runsc，RuntimeClass `gvisor`，`tests/kind/gvisor.sh`；22 项集群检查全过，代码看到的内核是 gVisor 的 4.4.0；`/proc/self/status` 没有 `NoNewPrivs` 行是它与真 Linux 的差别）。**Docker 后端在 gVisor 下也实测了**：`bash tests/integration/gvisor.sh` 起一个 docker-in-docker 守护进程（注册 runsc，容器用宿主的 cgroup 命名空间，所以 runsc 能应用内存和进程数限制，不需要宿主机 root），20 个隔离测试（含出口代理、文件操作）每次运行都在 gVisor 下，全过：内存炸弹被限额杀掉；fork 炸弹一秒内耗尽进程数上限，整个沙箱被杀（gVisor 把自己的线程算进上限，不是客户机的进程，所以 `--pids-limit` 要留够，16 起不来，我们默认的 64 可以）。**性能**（同一台机器，runc 对 runsc）：CPU 密集相同；4000 个小文件读写约 2 倍慢；`stat` 系统调用约 9 倍慢；300 MB 内存触碰约 4 倍慢；容器启动约 340 ms 对 640 ms。Kubernetes 上三者对比（Pod 从创建到完成，含镜像已在节点）：runc 约 3.7 s、gVisor 5–8 s、Kata 约 8 s；4000 个小文件读写：runc 0.18 s、gVisor 0.17 s、Kata 2.5 s（virtiofs）；`stat`：runc 0.06 s、gVisor 0.56 s、Kata 0.05 s；300 MB 内存触碰：runc 0.12 s、gVisor 0.5 s、Kata 0.55 s（嵌套虚拟化下页错误贵）。**Kata 也实测了**（Kubernetes 后端，kind 节点里装 Kata 4.3.1 的 Go 运行时 + Cloud Hypervisor，每个 Pod 一台虚拟机，`tests/kind/kata.sh`）：22 项集群检查全过，代码看到的是 Kata 客户机自己的内核 6.18.56；差别是内存型 `/tmp` 在客户机里没有 `sizeLimit`，写满时撞到 Pod 的内存上限被 OOM 杀掉，而不是 ENOSPC。QEMU 在这台机器（WSL2 嵌套 KVM）上客户机一启动就崩，Rust 运行时需要节点里没有的 D-Bus，所以用的是 Go 运行时加 Cloud Hypervisor。
- **服务需要容器引擎的套接字，那等于宿主的 root**。开发拓扑直接挂载 `/var/run/docker.sock`；生产应放在专用节点或虚拟机，或使用 rootless 引擎 / 套接字代理。Kubernetes 后端见下（`IDP_SANDBOX_BACKEND=kubernetes`，用 Job，不需要容器引擎套接字；在 kind 上验证过，见下）。成员文件的进出两个后端都有（Kubernetes 见 ADR D19），所以要搬文件不再非用套接字不可；出口代理两个后端也都有（Kubernetes 见 ADR D22，`deploy/kubernetes-egress`）。
- **调用者身份来自网关；要让这一跳有认证，得配上网关的公钥**：沙箱要求每个请求带网关转发的调用者（在 idp-mcp 里以 `identity: forward` 注册，idp-mcp ADR-0001 §12），工作区按它隔离。设了 `IDP_SANDBOX_CALLER_KEYS_FILE` 与 `IDP_SANDBOX_CALLER_AUDIENCE`（网关一侧是 `IDP_GATEWAY_CALLER_KEY_FILE`，idp-mcp ADR-0001 §13），沙箱只认网关签过名的调用者（ADR D18）。没设时身份没有签名：沙箱靠"只有网关能到达它的私网"相信网关，网络策略就是边界，启动日志里有一条告警。`IDP_SANDBOX_REQUIRE_CALLER=false` 只用于不经网关的开发运行（所有匿名调用共享一个所有者）。
- 单实例：工作区表在内存里，重启即清空（工作区本来就在内存里）。

## 许可证

[PolyForm Noncommercial License 1.0.0](LICENSE)。
