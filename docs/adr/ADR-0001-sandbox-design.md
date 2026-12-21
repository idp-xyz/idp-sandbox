# ADR-0001　IDP Sandbox 的设计（Agent 执行沙箱）

| 项 | 内容 |
|---|---|
| 状态 | 已接受（2026-11-06；决策人选择新建独立仓库 `idp-xyz/idp-sandbox`，方案由实现者推荐） |
| 范围 | `idp-sandbox`：让 Agent 在隔离环境里运行自己写的代码，并保存结果文件 |
| 依据 | idp-host ADR-0001 D1（HOST 不内建工具，工具都经 MCP 网关）与 D31（不使用厂商自带的 code interpreter，因为它绕过逐个工具调用的门控）；idp-mcp ADR-0001（上游由 Release 钉住、授权与审计在网关）；MCP 2026-07-28 |

## 1. 背景与边界

此前平台里没有"Agent 执行代码"的能力：HOST 的 harness 只能经网关调用已登记的工具。让模型写代码并运行，是一类常见的需求（数据处理、计算、格式转换），但也是风险最大的一类：模型的输出就是不可信代码，可能被提示词注入操纵。

这个组件只做一件事：给不可信代码一个**没有网络、资源有限、用完即弃**的运行环境。它不做：长期运行的服务、持久数据、包安装、GPU、交互式终端。

## 2. 决策

| # | 决策 | 理由 |
|---|---|---|
| D1 | **做成 MCP 上游服务，放在 idp-mcp 网关后面，不内建进 HOST** | HOST 的 D1 / D31 已定：工具都经网关。这样沙箱免费得到网关的授权（哪个角色能用哪些工具）、按钉住的 `inputSchema` 做参数校验、调用审计、漂移封锁和四眼发布；HOST、Workspace 一行都不用改 |
| D2 | **每次运行一个全新的容器**：无网络、只读根、用户 65534、丢弃全部 capabilities、`no-new-privileges`、seccomp、私有 IPC、`init`；内存（含交换）、CPU、进程数、`nofile`、`fsize`、墙钟时间、输出大小都有上限 | 没有状态可以泄漏到下一次运行；每一项对应一类已知的滥用（外联与渗出、提权、fork 炸弹、内存与磁盘耗尽、死循环、输出洪水） |
| D3 | **隔离后端可替换**：默认 Docker（runc，加固）；`IDP_SANDBOX_RUNTIME=runsc` 或 `kata` 用 gVisor / Kata；`Backend` 是接口，Kubernetes Job 后端见 D12 | runc 与宿主共享内核，对真正不可信的代码不够；换运行时应当只是配置 |
| D4 | **工作区 = 有大小上限的 tmpfs 卷**（内核执行配额），由一个很小的"锚"容器（`sleep`，4 个进程、16 MiB）持有 | 配额不是应用层的估算，满了就是 ENOSPC；文件只在内存里，工作区一删就没有了。Docker 的 local 卷驱动在没有容器使用时会卸载 tmpfs 并丢掉内容，所以需要锚（实现时踩到的，见 §4） |
| D5 | **文件读写走容器的标准输入输出，不走归档 API** | tmpfs 卷只在挂载它的容器的挂载命名空间里可见，`docker cp` 的归档 API 写进去的东西运行时看不到（实测）。读取用 `[ -f ] && [ ! -L ]` 与 `readlink -f` 拒绝符号链接与越界 |
| D6 | **调用方只能缩短，不能放宽**：镜像、语言、资源上限都是运维配置；调用方能选的是语言（枚举）、代码、超时（不超过上限）、路径（相对、无 `..`、不进 `.idp/`） | 沙箱的价值在于调用方（可能被注入的模型）改不了约束 |
| D7 | **工作区属于调用者**（D11）；id 仍是 128 位随机数；一次只允许一个运行；有总数、每个调用者与并发数的上限；空闲 30 分钟与存活 4 小时后回收；启动时按标签清扫上一个进程遗留的容器与卷 | M1 时网关不转发身份，id 只能是承载令牌；M2 起有了身份，id 是第二道防线 |
| D11 | **调用者身份来自网关（M2，idp-mcp ADR-0001 D40–D43）**：沙箱在 idp-mcp 里以 `identity: forward` 注册；网关把经过认证的 tenant、subject、roles 放进每个请求的 `_meta["io.idp.telos/caller"]`，并总是先删除客户端自带的同名键。沙箱把工作区绑到 `tenant/subject`：别的调用者（包括另一租户的同名用户）对它的任何操作得到的都是"不存在"，与一个从未存在的 id 不可区分；每个调用者最多 8 个工作区；请求不带身份就拒绝（`IDP_SANDBOX_REQUIRE_CALLER`，默认开） | 多租户、多用户共用一个沙箱实例不再依赖 id 的保密；按调用者限额才有意义；审计里有"谁"（subject 的哈希前缀） |
| D8 | **自己没有认证，只接受网关**：默认只监听回环；监听非回环地址必须设置 `IDP_SANDBOX_PRIVATE_NETWORK=true`（运维声明只有网关能到达） | 与 idp-mcp 的"上游在私网"一致；宁可启动失败，也不要被一个 `0.0.0.0` 的默认值暴露一个能执行代码的端口 |
| D9 | **审计只记元数据**：工具名、结果、耗时、工作区 id 的哈希前缀、代码的 SHA-256 前缀；不记代码与文件内容。内部错误（容器引擎的报错、路径）不返回给模型，只写日志 | 代码里可能有敏感数据；引擎错误会泄露部署细节 |
| D10 | **依赖：只用标准库**（Engine API 走 unix 套接字上的 net/http，附着标准输入用 HTTP 升级的原始连接）；MCP 的准入规则从 idp-mcp 复制，不共享代码 | 与 HOST 的 D13 相同 **补记（2026-11-19）**：`Mcp-Method` 请求头现在是必需的，通知也不例外。2026-07-28 的传输要求每个请求都带它，缺了就是 400 与 -32020（"Mcp-Method header is required"）；此前只在带了的时候才与请求体的方法比对（不一致仍是 400 与 -32020）。随 idp-mcp ADR-0001 D12（提交 a0ca6ce，网关改为要求该头）一起改；检查放在协议版本检查之后、通知返回之前，与网关一致：别的修订的客户端先被告知版本不支持，而不是缺一个本修订的头。后果：平台里不经网关、直接连本服务的检查（compose 的 e2e.sh 里 PATH D 与 PATH M 的伪造调用者检查，tests/kind/full.sh 的直连请求）必须带上这个头，否则得到的是 400 而不是它们期望的 403，这一改动要与平台的这几行在同一个版本里发布。本仓库的直连调用方（deploy/e2e.sh、测试）已加上。`internal/mcp` 的 `TestTheMethodHeaderIsRequiredAndMustMatchTheBody` 覆盖缺失、不一致与一致三种情形 |
| D12 | **Kubernetes 后端（M3）**：同一个 `Backend` 接口，只用 Kubernetes REST API（net/http）。工作区是 PVC；每次运行是一个 Job（`backoffLimit 0`、`activeDeadlineSeconds`、Pod 的加固与 D2 一一对应：非 root、只读根、丢弃 capabilities、seccomp、不挂令牌、requests = limits）；没有 exec，所以代码与文件放进 ConfigMap 挂载，结果从 Pod 日志读，stderr 靠包装命令与随机标记分开；无网络由运行命名空间里的 NetworkPolicy 保证，服务与运行分在两个命名空间，服务账号在运行命名空间只有最小的 Role，另有 ResourceQuota 与 LimitRange | 套接字等于宿主 root（§5）；Job 后端让沙箱不再需要容器引擎，并能用 RuntimeClass 换 gVisor / Kata。没有 exec / attach，是为了 RBAC 里不授予它们：服务账号被攻破时也不能进入别人的运行 |
| D13 | **经白名单的出口代理（M3）**：运行默认没有网络；运维配置了出口代理（`idp-sandbox-egress`，`IDP_SANDBOX_EGRESS_PROXY`）时，`sandbox_run` 多一个 `network` 参数，取 `none`（默认）或 `egress`。`egress` 的运行得到自己的、`Internal` 的网络（没有网关、没有路由出去），网络上只接着代理（用完即断开并删除），并设置 `HTTP_PROXY` / `HTTPS_PROXY`。代理按**主机名**白名单（精确名或 `*.后缀`，空表示全部拒绝）和端口白名单放行 CONNECT 与明文 HTTP 转发，并**自己解析、自己检查地址**：回环、私网、链路本地（含 169.254.169.254）、CGNAT、多播、未指定地址一律拒绝，所以白名单里的名字指向内网、或 DNS 重绑定，都进不去；有并发数、隧道时长和字节数上限，每次放行与拒绝都记日志 | 不能联网就不能装包、调 API，这是真实需求；放开必须是运维的决定、有边界、可审计。每次运行一个网络，是因为共享网络里并发运行（可能属于不同调用者）能互相连接。`network` 参数让工具的 schema 变化，网关钉住 schema，所以启用出口要重新发现并评审服务器（这是想要的）；没配置代理时 schema 里 `network` 只有 `none` |
| D14 | **office 运行档位（平台 ADR-0002 阶段 0，2026-11-13）**：运维用 `deploy/office/build.sh` 构建镜像 `idp-sandbox-office:<版本>`，即 python 运行镜像加上 [OfficeCLI](https://github.com/iOfficeAI/OfficeCLI)（Apache-2.0）的 linux-x64 单文件二进制。版本与 SHA-256 钉在脚本里（现为 1.0.159，2026-10-27 发布，与 release 的 SHA256SUMS 和 GitHub API 摘要都对过）；构建用 `--network none`，构建后在同样的限制下冒烟一次。设了 `IDP_SANDBOX_OFFICE_IMAGE` 才出现 `language: office`：在这个镜像里以 POSIX shell 运行脚本，`officecli` 在 PATH 上，隔离与限额和其他运行完全相同，调用者仍不能选镜像（D6）。`sandbox_run` 的 `language` 参数带上每种语言的说明，模型能据此选择。镜像的环境变量与原因：`OFFICECLI_SKIP_UPDATE=1`、`OFFICECLI_NO_AUTO_INSTALL=1`（运行没有网络）；`OFFICECLI_NO_AUTO_RESIDENT=1`（默认 `create` 会在后台起常驻进程缓存文档，运行一结束它就随容器消失，未写回的修改会丢，还占进程配额）与 `OFFICECLI_RESIDENT_FLUSH=each`（Agent 仍会显式 `officecli open`，它自带的参考资料推荐这样做，真实模型实测就这么做了：每次修改立即写回，常驻进程随运行消失也不丢东西）；`DOTNET_EnableDiagnostics=0`（不在 `/tmp` 建调试管道与诊断套接字）；`DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1`（镜像没有 ICU，不设则 .NET 启动即退出；只影响按地区的格式与排序，不影响中文等文字本身）；`DOTNET_EnableWriteXorExecute=0`（.NET 的 W^X 双重映射用 `ftruncate` 给一个内存文件定大小，而运行的文件大小上限 `fsize` = 工作区配额同样限制它：8 MiB 时实测 `PAL_SEHException` 中止，64 MiB 时通过；关掉它，档位就不依赖工作区配额的大小。代价是 JIT 代码页不再写执行分离，进程本身仍在无网络、只读根、无能力、seccomp 的隔离里） | Agent 要读、改、生成 Word / Excel / PowerPoint 文件；OfficeCLI 不需要 Office，单文件、离线可用。它的 MCP 模式是 stdio 服务器（`officecli help` 所述），不适合直接登记为网关上游（平台 ADR-0002 第 1 节），所以以命令行的方式放进沙箱，沿用沙箱的全部隔离 |
| D15 | **成员文件的进出（平台 ADR-0002 阶段 1，2026-11-13）**：运维设了 `IDP_SANDBOX_FILES_URL`（Workspace 的内部文件端点）才多出两个工具。`sandbox_import_file {workspaceId, source, path}` 把成员附在这次请求上的文件拷进工作区；`sandbox_export_file {workspaceId, path, target, name?}` 把工作区里的文件交给成员，成员在这次请求上看到并下载，结构化结果是 `deliveredFile {ref, name, size, sha256, mediaType}`。模型写的是 `attachment:1`、`output` 这样的占位，参数的 `format`（`idp-attachment`、`idp-delivery`）告诉 idp-host 哪个参数收文件（idp-host D37），它在模型这一轮之后、调用到达网关之前换成 Workspace 为这次运行签的票据（读票据指向一个文件，写票据允许交付），所以模型和网关的调用记录里都没有票据，字节只在沙箱与 Workspace 之间走，不经过模型。沙箱不验签（Workspace 验签名、受众与过期），只先看票据的 `tenant_id`/`sub` 是不是这次调用的调用者、种类对不对，不是就不去 Workspace（纵深防御）。两个方向都检查文件（`internal/files.Check`）：扩展名在白名单里（.docx .xlsx .pptx .pdf .png .jpg .jpeg .csv .txt .md），带宏的格式（.docm .xlsm .pptm 等）与包里的 `vbaProject.bin` 拒绝，内容要与扩展名相符（魔数；文本须是 UTF-8 且无 NUL），Office 包限 10000 个部件、解压后 256 MiB、单部件压缩比 200、部件名不能越出包；交付的文件名只留一个路径元素。单个文件上限 `IDP_SANDBOX_TRANSFER_MB`（默认 25，不得大于工作区）。读票据出示一次就用掉（idp-workspace D27），所以导入先确认工作区是调用者的、路径合法（`Manager.CanPut`），再去 Workspace 取：工作区 id 或路径写错不会白白用掉附件；第二次导入时把 Workspace 的话原样交给模型（"已经拷进过工作区，接着用那一份"）。Docker 后端：字节经标准输入进（D5），出则从附着流读，不经日志驱动（见第 4 节），`sandbox_read_file` 也改为从附着流读。Kubernetes 后端起初不提供（ConfigMap 与 Pod 日志不能原样搬二进制，配了 `IDP_SANDBOX_FILES_URL` 时服务拒绝启动），2026-11-17 起由 D19 提供 | 阶段 0 只能生成文件，成员拿不到，也给不了自己的文件。让模型经 `sandbox_write_file` 传 base64 会把整个文件塞进上下文、调用记录和网关审计，25 MiB 的文件根本放不进；票据让字节绕开模型，换占位让票据也不进模型和网关的记录 |
| D16 | **office 档位增加 `sheetskel`（2026-11-17，配合 idp-host D41）**：镜像里多一个只靠标准库的 `/usr/local/bin/sheetskel`。`sheetskel FILE.xlsx` 打印每个工作表的名字、使用范围、表头和下一行，张数、列数和总长度都有上限。构建仍是 `deploy/office/build.sh` 的 `--network none`，不把 openpyxl 或别的第三方包装进镜像。`language: office` 的说明里写明用它看现成的工作簿，而不是自己拆包 | 报价表那次运行把九十多步花在用 Python 的 zipfile 拆 xlsx、反复打印上。缺的是一次就能看到表结构的命令，不是一个通用表格库。openpyxl 要在构建时联网或把轮子钉进仓库，而这条命令用标准库就够，也进不了运行时的安装 |
| D17 | **office 档位读 PDF、写 PDF、处理 Markdown（2026-11-17；决策人选定"读 PDF、生成带中文字体的 PDF"，Word / Excel / PowerPoint 转 PDF 不做）**：镜像增加五个 wheel、两个字体文件和字体的许可文本，逐个按 SHA-256 钉在 `deploy/office/build.sh`，下载后校验，`pip install --no-index --no-deps` 装入并以 `pip check` 确认没有缺的依赖，构建仍是 `--network none`。读：pypdf 6.21.4（BSD-3-Clause），加 pycryptodome 4.3.0，pypdf 用它打开 AES 加密的文件。写：reportlab 5.1.0（BSD）及其声明的依赖 Pillow 13.0.0 与 charset-normalizer 3.5.2。字体：Noto Sans SC 2.004 的常规与粗体（Google Fonts 的静态 TrueType 文件，SIL OFL 1.1），连同 `OFL.txt` 放在 `/usr/share/fonts/truetype/noto/`。两个命令：`pdftext FILE.pdf` 按页打印文字，默认至多 12,000 字节、至多读 12 秒，停下时写明接着读的命令；`--pages`、`--layout`（保留横向位置，表格的一行仍是一行）、`-o`（写入文件，不限大小）、`--password`、`--check`（只报页数，打不开则退出码 1）；没有文字层的页写明是扫描件、这里没有 OCR。`md2pdf IN.md OUT.pdf` 把 Markdown 排成 A4 的 PDF：标题、段落、列表、表格、围栏代码、引用、分隔线、链接、本地 PNG / JPEG 图片、页脚页码；中文用内嵌的 Noto Sans SC；九列以上的表格转横向；`--dump` 只输出读到的结构。`language: office` 的说明里写了这两个命令，所以 `sandbox_run` 的 schema 变了：已经在运行的部署升级沙箱服务后，要在网关重新 discover、评审、发布（D16 改说明时同样如此） | 文件通道本来就收 `.pdf` 与 `.md`（D15），镜像里却没有任何能读写 PDF 的程序，也没有一个字体文件。Markdown 是纯文本，读写不需要工具。模型最顺手的输出就是 Markdown，所以"生成 PDF"做成"写 Markdown，一条命令排版"，不让它每次自己写排版脚本、自己找字体。reportlab 只内嵌 TrueType 轮廓的字体，Noto CJK 发行版是 OpenType（CFF），所以取 Google Fonts 的静态 TrueType 版。没有选 PyMuPDF（AGPL）与 fpdf2（LGPL，同样要 Pillow）。pypdf 与 pycryptodome 没有取最新版（7.1.0 发布才 4 天，4.5.0 才 2 天），取的是发布满两周的版本。读取有字节与时间上限，是因为模型读到的工具结果至多 16 KiB（idp-host D40），一次运行默认 20 秒；说明里写明下一条命令，模型不用猜怎么接着读 |
| D18 | **调用者要有网关的签名（2026-11-17，idp-mcp ADR-0001 D44）**：设了 `IDP_SANDBOX_CALLER_KEYS_FILE`（网关的公钥，PEM，P-256，可以放几把）与 `IDP_SANDBOX_CALLER_AUDIENCE`（本服务在 idp-mcp 里登记的端点，如 `http://sandbox:8570/mcp`）之后，每个 `tools/call` 必须在 `_meta["io.idp.telos/caller-assertion"]` 里带网关签的断言。沙箱检查：ES256、`typ` 是 `idp-caller+jwt`、`kid` 是它持有的公钥、签名验得过、`aud` 是自己、没过期（允许 30 秒时钟差，有效期超过 5 分钟的不收）、`req` 等于它自己对这次请求算出的摘要、`jti` 没见过。通过后调用者取自断言，`io.idp.telos/caller` 那份没签名的不再看；不通过则 403，原因只写日志，工具不运行。`tools/list` 与 `server/discover` 不需要调用者（网关的漂移检查没有调用者）。只设其中一个变量则拒绝启动；两个都没设时行为同 D11，启动时写一条告警。验签只用标准库（D10），规范化 JSON 的规则从 idp-mcp 复制 | D11 把工作区绑在调用者上，而调用者是一段谁都能写的 JSON：沙箱的网络上任何能连到 8570 的东西都能自称任何人，读走那个人的工作区。有了签名，网络策略从"唯一的边界"变成"第二层"。`req` 与 `jti` 让截获的断言既不能换成别的调用，也不能把同一个调用再发一次 **一致性向量（2026-11-19）**：验签规则有一份与 idp-mcp、idp-web 共用的判例：平台发布的一致性向量 `idp-contracts/vectors/caller-assertion/v1.json`（格式与用例见同目录 README），本仓库的副本是 `internal/mcp/testdata/caller-assertion-v1.json`，`caller_vectors_test.go` 让每个用例经过真实的 `CallerVerifier` 与服务器的 `tools/call`，结果必须与文件一致（接受则得到同一个调用者，拒绝则原因相同，重放按顺序）。向量由 idp-mcp 用真实的签名代码生成：`cd idp-mcp && go test ./internal/gateway -run TestCallerVectors -update`，再把同一份复制到四处（idp-contracts、idp-mcp、idp-sandbox、idp-web），四份必须一起改，`idp-contracts/tools/validate.py` 检查逐字节相同。已被向量覆盖的手写反例（`TestAnAssertionIsRefusedForAnotherRequestServerOrTime`）已删除 |
| D19 | **Kubernetes 后端也搬任意内容的文件（2026-11-17）**。没有 exec，也没有通到 Pod 的字节流，所以两个方向各用一种它本来就能做的事。**进**：文件切成每块 1,000,000 字节（API 服务器对一个 ConfigMap 的键与值合计限 1 MiB），每块一个 ConfigMap（`binaryData`），用一个 projected 卷把它们按 `c00000`、`c00001` … 挂进同一个 `file` Job，`cat` 拼成文件并核对字节数，写不全就删掉；ConfigMap 随 Job 一起删除。大文件的写入在服务内串行（一次几十个 ConfigMap，而运行命名空间的配额是 48 个）。**出**：第一个 Job 报文件大小与 SHA-256；不超过 3 MiB 的文件在同一个 Job 里以 base64 打进日志，更大的由后续 Job 每个读 3 MiB（`dd` 加 `base64`），至多 3 个同时进行；拼回后核对 SHA-256，对不上就是"文件在读的过程中变了"。每个 Job 都先做 Docker 后端那两条检查（是普通文件、`readlink -f` 仍在 `/work` 里）。后端实现 `BinaryFiles` 与新的 `BinaryReader`（`sandbox_read_file` 仍走原来读日志的路径，它只读文本）；`MaxWriteBytes` 是后端自己的上限，超过就不碰集群。服务账号的 Role、命名空间的配额都没有改 | 成员的文件此前只能走 Docker 后端，而 Docker 后端要容器引擎套接字（第 5 节）；想用 Job 后端、想用 Kata 的部署就没有文件通道。base64 是因为 Pod 日志是文本：容器运行时按行存、kubelet 按大小轮转，原样打二进制会坏（Docker 后端在第 4 节踩过同一个坑）。3 MiB 一块：base64 之后连同运行时给每行加的前缀约 6.5 MiB，在 kubelet 默认的 10 MiB 日志文件之内，不会被轮转掉。不给服务账号加 `pods/exec`、不起一个常驻的文件中转 Pod：D12 不授予 exec 的理由没有变，常驻 Pod 则要在运行命名空间里开一个能进出的口子 |
| D20 | **Kubernetes 后端启动时自己验一次"无网络"（2026-11-17）**。服务在开始服务之前起一个 Pod：标签与一次运行完全相同（`idp.sandbox/role=run`），不挂工作区，同样的加固，用辅助镜像的 `nc` 去连 API 服务器（服务自己用的那个地址）。连得上，说明运行命名空间的 NetworkPolicy 没有应用，或者集群的 CNI 不执行它：`IDP_SANDBOX_NETWORK_CHECK=enforce`（默认）拒绝启动并说明原因，`warn` 记一条错误日志后照常启动，`off` 不查。辅助镜像里没有 `nc`、探测 Pod 跑不起来，在 `enforce` 下同样拒绝启动。API 服务器地址是回环地址时（集群外的开发运行）跳过并告警 | D12 的"无网络"是一条 NetworkPolicy，而 NetworkPolicy 在不执行它的 CNI 上什么也不做，也不报错：运行能连集群、能连外网，没有任何迹象（第 5 节："否则无网络不成立"）。这个前提此前只写在文档里。探测的是 API 服务器：它是每个 Pod 在没有策略时都连得上的地址，也是不可信代码最不该碰到的东西 |
| D21 | **出口白名单按租户（2026-11-18）**。运维给沙箱服务和出口代理同一把密钥（`IDP_SANDBOX_EGRESS_KEY_FILE`、`IDP_EGRESS_KEY_FILE`，至少 32 字节）。服务为每次要网络的运行签一个凭据：调用者的租户、代理在这次运行的网络上的地址、过期时间（运行的超时加 60 秒）、工作区的短哈希，HMAC-SHA-256；凭据放在这次运行的代理地址里（`HTTP_PROXY=http://run:<凭据>@<代理>:<端口>`），HTTP 客户端把它作为 `Proxy-Authorization: Basic` 发出，代理不把它转给目标。代理有密钥时，没有有效凭据的请求一律 407；凭据必须是在它声明的那个地址上收到的。代理的 `IDP_EGRESS_TENANTS_FILE`（YAML：`default: {hosts, ports}`、`tenants: {<租户 id>: {hosts, ports}}`）给出各租户的白名单：**列出的租户只用自己的名单，不叠加默认名单**（列出而 `hosts` 为空就是什么都到不了）；没列出的租户用 `default`，文件里没有 `default` 就用 `IDP_EGRESS_HOSTS` / `IDP_EGRESS_PORTS`。租户取自转发来的调用者，不是工具参数（`sandbox_run` 的 schema 不变，带 `tenant` 参数的调用被拒）。代理的每条放行与拒绝日志多了租户与工作区短哈希。不设密钥时与此前完全一样：一张名单对所有运行；只设了租户文件而没有密钥，代理拒绝启动 | 此前一张名单对所有调用者一样（第 5 节）：一个租户需要的主机，所有租户的代码都到得了。按租户而不是按人或角色：白名单是企业对"哪些外部来源可信"的决定，是租户一级的事；人和角色的差别已经由网关的授权管（谁能调 `sandbox_run`）。凭据而不是让服务把"哪个网络属于哪个租户"登记给代理：代理不用保存状态，也不用多一个要认证的管理接口；它只需要密钥和名单。对称密钥而不是签名密钥对：能签凭据的只有服务，而服务与代理由同一个运维管，代理本身就是执行点，拿到密钥的人也拿到了代理。绑定地址是为了凭据离开了这次运行的网络就没用；运行里的代码读得到自己的凭据，这无妨，那就是它自己的租户。列出的租户不叠加默认名单，是为了运维能给某个租户比默认更少的东西 |
| D22 | **Kubernetes 后端的出口（2026-11-18）**。与 D13 是同一个代理（`idp-sandbox-egress`），在集群里是服务命名空间的一个 Deployment 加 Service，由 `deploy/kubernetes-egress` 部署（叠在 `deploy/kubernetes` 上的一层 kustomize）；不应用这一层，运行仍然完全没有网络。要网络的运行只是 Pod 多一个标签 `idp.sandbox/network=egress`：只有调用者要了网络的运行会带，文件操作和 D20 的探测不带。两条固定的 NetworkPolicy 以这个标签为准：运行命名空间里，带标签的 Pod 只能连代理的 Pod 的 3128 端口，没有 DNS、没有别的 Pod、没有集群外地址；服务命名空间里，代理只接受这些 Pod 的连接，出站只到集群 DNS 和公网地址的 443 / 80（私网、回环、链路本地、CGNAT、多播网段都排除在外）。运行 Pod 没有 DNS，所以服务在每次运行前自己解析代理的 Service 名（`IDP_SANDBOX_EGRESS_PROXY`，也可以直接写地址），把 cluster IP 写进 `HTTP_PROXY` / `HTTPS_PROXY`。这层清单默认要求凭据（D21）：密钥是运维自己建的 Secret，服务和代理各挂一份；名单是 kustomize 从 `tenants.yaml` 生成的 ConfigMap（名字带内容哈希，改了名单代理就滚动），随仓库发布的名单什么都不放行。Kubernetes 上的凭据不绑定代理地址，有效期是运行的超时加 Pod 启动的宽限（30 秒）再加 60 秒。启动探测（D20）多一步：配了出口时，再起一个与出口运行同标签的 Pod，去连 API 服务器和代理。连得上 API 服务器，说明放出口运行出去的那条策略放得太宽，`enforce` 下拒绝启动；连不上代理只记一条告警。服务账号的 Role 没有变 | 用标签加固定策略，而不是像 Docker 后端那样每次运行建一个网络：在 Kubernetes 里那相当于每次运行建一条 NetworkPolicy，服务账号就得有写 NetworkPolicy 的权限，服务被攻破时能给任何 Pod 放行。固定的策略随清单由运维审查，服务只能决定一个 Pod 带不带标签。运行之间不需要各自的网络：运行命名空间对所有 Pod 拒绝入站，两个出口运行互相连不上。代理放在服务的命名空间：它是运维的代码、拿着密钥，运行命名空间里只应当有不可信的 Pod；它没有 Kubernetes API 的凭据。运行 Pod 不给 DNS：DNS 本身就是一条出路，而经代理的客户端不需要解析，主机名交给代理解析并检查。代理的出站策略把代理自己的地址检查又做了一遍：两层互不依赖，代理有缺陷或 `IDP_EGRESS_ALLOW_PRIVATE` 被误开，都打不开集群内网。凭据不绑定地址：所有运行连的是同一个 Service 地址，代理看到的本地地址是自己的 Pod 地址；运行 Pod 的地址要到 Pod 建出来才有，而凭据在建 Pod 时就得写进环境变量。连不上代理不拒绝启动：那不暴露任何东西，而且代理可能比服务晚就绪。**补记（2026-11-19）**：地址检查缺了一批：0.0.0.0/8 里除 0.0.0.0 以外的部分、240.0.0.0/4 与 255.255.255.255、198.18.0.0/15、192.0.0.0/24、文档网段（192.0.2.0/24、198.51.100.0/24、203.0.113.0/24、2001:db8::/32），以及内嵌 IPv4 地址的 IPv6 地址（NAT64 64:ff9b::/96、6to4 2002::/16、Teredo 2001::/32），例如 64:ff9b::7f00:1、2002:7f00:1:: 在有这种转换的网络里会连到 127.0.0.1；NetworkPolicy 的 except 也缺同样的 IPv4 网段。发现方式：为 idp-web 做计划时评审（平台 ADR-0003 附录 C），此前没有任何测试覆盖这些地址。现在的规则：不再是凭记忆列的名单，而是 IANA 的 IPv4 与 IPv6 特殊用途地址登记表里“Globally Reachable”为 False 的全部网段（`internal/egress` 的 `notGloballyReachable`，一张表，注释写明登记表与取表日期）；有少量可全球到达例外的网段（192.0.0.0/24、2001::/23）整块拒绝；内嵌 IPv4 的 IPv6 网段整块拒绝，`EmbeddedIPv4` 给出它们会到达的地址。NetworkPolicy 的 except 补上对应的 IPv4 网段，`tests/deploy` 逐个 /24 比对代理的拒绝与策略的排除。没有这次修正会失败的测试：`TestEveryAddressTheIANARegistriesMarkNotGloballyReachableIsBlocked`、`TestEmbeddedIPv4ShowsWhatATranslatedAddressWouldReach`（`internal/egress`）和 `TestEgressProxyTakesOnlyEgressRunsAndReachesOnlyPublicAddresses`（`tests/deploy`，用旧的 networkpolicy.yaml 会失败）。带区域（zone）的 IPv6 地址（`fe80::1%eth0`）一律拒绝：区域指向本机网卡，而 `netip.Prefix.Contains` 对带区域的地址恒为 false，只查表会放过它们（`TestEveryZonedAddressIsBlocked`） |
| D23 | **office 档位增加 `sheetmap` 与 `sheetcheck`（2026-11-19，配合 idp-host D41、D42）**。**测量**：2026-11-19，本地模型三次做"把一份 282 KB 的乱价格表整理成干净的新工作簿"，用了 71、76、82 步，17 到 23 分钟；85% 的时间在模型，一步 7 到 13 秒，所以时间就是步数。214 个沙箱步里约 73% 在看（读源表、一张一张摸清结构、检查产物），15% 写脚本，11% 写目标文件，6% 以错误结束。一次运行的开头约 20 步是：把每张表倒成文本，再自己写 map.py、peek.py、blocks.py 去找一张表里**好几个表**（标题行、费率表、旁边或下面的另一张表、备注）的块结构，每步只跑一张表；结尾约 17 步是分小块检查产物（表名、一个范围、一个单元格的样式、行数、validate）；中间同一个生成脚本被换名重写（build.py、build2.py、gen.py）。`sheetskel` 只给每张表的名字、范围、首行和下一行，对一张表里有多个块的情况不够。**决定**：镜像里再加三个只靠标准库的文件，`sheetmap`、`sheetcheck` 和它们共用的读取模块 `sheetlib.py`（都在 `/usr/local/bin`），`sheetskel` 原样保留（旧的 skill 与已记录的运行都用它）。（1）`sheetmap FILE.xlsx [-o DIR]`：流式读每张表，用"空行、空列隔开的矩形"切块（合并区域算占用，所以合并的标题不会被切开），打印每个块的范围、行列数、单元格数、数字占比、标题行与表头行（表头只是按"开头几行没有数字"猜的，猜的会标明）、合并区域、"内部有一列几乎全空，可能是两张表被连在一起"的提示、一两个单元格的小块合并成一行；字节数有上限（11,000，工具结果上限是 16 KiB，旧结果之后会被截到约 1,200 字节，所以最前面先写文件名、数量和导出目录，再按工作表一行一行列，之后才是块的明细；版面完全相同的两张表只写一行"与第 N 张相同"）；同时把每张表导成 `DIR/sNN.tsv`（默认 `FILE.sheets/`），外加 `index.tsv`、`blocks.tsv`、`merges.tsv` 和有公式时的 `sNN.formulas.tsv`；`--sheet N|名字` 只打印一张表的全部块。**导出格式**：UTF-8、制表符分隔、无表头、不加引号；第 k 行就是工作表的第 k 行，第 k 个字段就是第 k 列（A 在最前），所以块的范围可以直接当行号、字段号用，`grep -n` 的行号就是工作表的行号；单元格里的制表符、换行、反斜杠写成 `\t`、`\n`（`\r`）、`\\`；数字写存储的值（0.15，不是 15%），最多 15 位有效数字；日期写 `2026-11-19` 或带时间；公式单元格写缓存值，公式本身与缓存值在 `sNN.formulas.tsv`；合并区域**不填充**，值留在左上角单元格，其余为空（填充会凭空造出单元格并让数字被重复计数；区域列在 `merges.tsv`）。选 TSV 而不是 CSV，是因为 CSV 的引号换行让"行号 = 工作表行号"不成立，而脚本里 `line.split("\t")` 就够了；代价是 TSV 不区分文本 `123` 和数字 `123`，所以这个区别写在块的明细里（"N numeric-looking text"）。（2）`sheetcheck OUT.xlsx [--source SRC.xlsx|DIR] [--no-validate]`：一次报告产物的工作表与使用范围、行列数、块内的空单元格、被一个空行或空列切开的表、重叠或可疑的合并区域（重叠、合并区下被藏起来的值、单格合并、过大）、存成文本的数字、表头（有没有、空表头、重复表头、数字与文本混在一列）、`officecli validate` 的结果（PATH 上有 officecli 才跑，没跑就写"NOT RUN"，不会写成通过）；给了源工作簿或 `sheetmap` 的导出目录，就再做对账：源的数字单元格数与不同数值，在产物里（按值，不管在哪）出现多少、只作为文本出现多少、缺了哪些；产物里源没有的数；每个源块的数字有多少在产物里、产物里有没有一个至少一半大的块；文本单元格同样。每一节都写明"checked"与"not checked"。它只报告，不判断：能读就退出 0，列出发现；读不了退出 1。（3）skill 的说明（平台 `deploy/compose/e2e.sh`）把"读工作簿"一段换成 `sheetmap`，"检查"一段加上 `sheetcheck`，另加两条习惯：独立的查看放进一个命令；脚本原地修改，不换名重写。**没有做的**：块的检测只看空行空列，两张表之间没有空行空列（紧挨着，或被一个杂散单元格连着）就会被当成一个块，只有"几乎全空的内部列"这一种提示；表头是猜的；对账只按值，不知道哪个值去了哪里，也不知道单位和舍入；类型在 `--source` 给导出目录时是猜的；没有读样式（颜色、列宽、数字格式），所以"看起来对不对"仍要靠别的办法；不能替模型决定产物该是什么样。**实测结果（2026-11-19 当天，三次重复，判据事先定好）：这个决定没有达到目的，工具留在镜像里，但不向模型宣布。**价格表一例：之前 94/74/75 步，用了 `sheetmap`/`sheetcheck` 之后 108/119/102 步，耗时 33 到 36 分钟，之前是 18 到 29 分钟；判据（中位数从 76 降到 50 以下）没有达到，主例反而变差。没见过的运价表（另一家承运商，同样的要求）65/67/60 变成 77/62/45；没见过的邮编表（六张表并成一张）20/29/26 变成 20/23/19。全部都交付了。运行里看到的：模型只用了一次 `sheetmap`，然后仍然一张表一步地读数据，只是现在读的是 TSV 导出；生成脚本照旧换名重写；skill 里“一个命令做多个查看”“原地改脚本”两条习惯没有被照做。所以块结构不是瓶颈，模型的工作方式才是。处理：skill 改回 `sheetskel`（平台提交 2fc1e25），`language: office` 的说明也改回逐字相同的 `sheetskel` 句子（2026-11-20，保证工具说明与 skill 一致；曾有一版说明点名 `sheetmap`、`sheetcheck`，提交 da86df8）；`sheetmap`、`sheetcheck`、`sheetlib.py` 与它们的测试保留在镜像里，不向模型宣布。更强的模型，或另一种工作方式（例如由宿主而不是模型来决定一步里做几件事），也许会用上它们，这没有测过。**升级步骤**：改说明就是目录漂移；带着 da86df8 那一版说明的部署要对沙箱服务器重新 `discover`、评审、重新发布 Release（RUNBOOK 第 1 节）；只换镜像不需要。compose 的验收（`deploy/compose/mcp_setup.py`）每次重新注册并批准目录，自然带上当前的说明。 | 三次运行里，把一张表里的多个块找出来是一个问题而不是一个动作，模型用了 20 步，每次自己写一套脚本；检查也是 17 步一小块一小块地看。一个命令能给出的信息，不该分成二十步。导出成文件而不是全打印，是因为 stdout 有 16 KiB 的上限且旧结果会被截断，数据要放在磁盘上让一个脚本读。检查工具要逐节写明"没查什么"，是因为模型会把一个没有内容的"ok"当成已经验证过（D41、D42 的测量里 validate 与交付顺序就是这样才起作用的）。不新增第三方包：标准库够用，镜像体积不变 |
| D24 | **已检查的地址按 Happy Eyeballs（RFC 8305 第 4、5 节）拨号：交错地址族，250 ms 错开，先连上的赢，其余取消、晚到的关闭** | 原来按解析器的顺序一个接一个地拨，第一个地址是不通的 IPv6 时，整个预算（或每个死地址的超时）花在它身上；真实的例子是 www.fedex.com 在没有 IPv6 路由的网络上。检查、不重新解析、代理都没有变。默认 IPv4 先拨，可用 `IDP_EGRESS_DIAL_FAMILY` 改；细节与反向验证见本文件末尾的“D24”一节。 |
| D25 | **office 档位把文档转成带定位标记的 Markdown，给知识库摄入用（2026-11-25，idp-cmi 的 KB3；计划见平台 `docs/adr/knowledge-base-plan.md` 第 5 节，实测见 `docs/adr/kb3-step1-measurements.md`，输出格式见 `docs/adr/kb3-converter-format.md`）**。**问题（实测）**：`officecli view text` 对 DOCX 不输出表格单元格（只写 `[Table: 7 rows]`）也不标标题层级；XLSX 大表整张读进内存（12 万行、5.9 MB 的文件 736 MB），在默认的 256 MiB 下 `OutOfMemoryException`、输出为空、**退出码仍是 0**；`pdftext` 默认 12 秒、12000 字节就停；DOCX 与 XLSX 的文件里没有页码。**决定**：镜像里加 `ooxml2md`（只用标准库，与 `sheetmap` 共用 `sheetlib.py` 的日期与数字格式化），`pdftext` 加 `--markdown`。（1）`ooxml2md IN.docx\|pptx\|xlsx -o OUT.md`。DOCX：标题带层级（段落或样式的大纲级别，样式名 `Heading N`、`标题 N`、`Title`，沿 `basedOn` 找），段落、有序与无序列表（读 `numbering.xml`，按级缩进），表格是 Markdown 表且单元格文字都在（`gridSpan` 与 `vMerge` 保持列数；嵌套表压成单元格里的文字），显式分页符（`w:br type=page`、`pageBreakBefore`）写 `<!-- page: N -->`，每个表前写 `<!-- table: N rows x M cols -->`；内容控件、文本框（回退副本不重复）里的文字写出，修订删除的文字、页眉页脚、脚注、批注不写。PPTX：按 `sldIdLst` 的演示顺序，每张 `<!-- slide: N -->`，标题 `# `、正文（占位符里的是列表）、表格、组里的形状，备注页文字在 `<!-- notes: slide N -->` 之后。XLSX：用 `iterparse` 流式读，两遍（第一遍只数行、算外框、记下用得到的共享字符串序号，第二遍写），不载入整个工作簿，行读完就清空父节点；每个可见工作表 `<!-- sheet: NAME range: A1:F100 -->`，表是 Markdown 表，**第一列是 Excel 行号**、列头是列字母，所以任何一段行都有现成的 `NAME!A12:F40`；每表至多 1 万个非空行、200 列（A 到 GR），超出的不写，并写 `<!-- truncated: sheet NAME, rows kept 10000 of N -->`（列超限同理）；隐藏的表跳过并写 `skipped`。**文档里的 `<!--` 一律写成 `&lt;!--`**，所以文档作者伪造不了标记。（2）`pdftext FILE.pdf --markdown OUT.md`：每页 `<!-- page: N -->` 后是该页文字，没有文字层的页另写 `<!-- no-text: page N, no text on this page: ... -->`；不受 12 秒与 12000 字节的限制（由运行的时限管），结果至多 64 MiB。（3）**退出码**两个命令一样：0 只在写出了有正文的非空结果时；1 其它错误；2 用法；3 不支持（旧二进制格式、带宏、加密、要密码）；4 损坏；5 超限（输出过大、嵌套超过 200 层、内存超过上限）；6 没有任何正文（PDF 上就是扫描件，此时不写文件）。结果先写 `OUT.md.part` 再改名，失败不留 `OUT.md`；截断是 0。`ooxml2md` 给自己的进程设了地址空间上限（默认 768 MiB，容器的内存更小则取其四分之三），所以一个要更多内存的文件得到退出码 5 和一句话，而不是被运行的内存限额杀掉、什么也不说。（4）**`language: office` 的说明改了**（加了 `ooxml2md` 与 `pdftext --markdown` 两句），所以 `sandbox_run` 的 schema 变了：**网关钉住的目录变了，已经在运行的部署，升级沙箱后要在网关重新 discover、评审、发布**（D16、D17 的老规矩；README 与 RUNBOOK 都写了）。（5）**摄入实例的配置**（不改代码，都是已有的环境变量，依据见下面的实测）：`IDP_SANDBOX_TRANSFER_MB=50`、`IDP_SANDBOX_WORKSPACE_MB>=160`、`IDP_SANDBOX_TIMEOUT_S=300`（网关的 `IDP_CALL_TIMEOUT` 要更大，所以摄入走专用网关）、`IDP_SANDBOX_MEMORY_MB=512`（服务容器至少 1 GiB：传输时一份文件在服务进程里放两份加运行时，实测 48.5 MiB 约 223 MiB，每路并发约 110 MiB）、`IDP_SANDBOX_MAX_CONCURRENT=8`、**`IDP_SANDBOX_MAX_PER_CALLER` 至少等于并发数（建议 16）**（摄入只有一个工作负载身份，所有工作区都是这一个调用者的）、`IDP_SANDBOX_IDLE_MIN=5`、自己的 `IDP_SANDBOX_OWNER`（启动清扫只碰同一标签）、自己的 `IDP_SANDBOX_FILES_URL`（指向 idp-cmi 的内部文件端点；一个实例只有一个文件端点）；Kubernetes 上自己的运行命名空间，`ResourceQuota` 的 `configmaps` 至少 60（D19 把 50 MiB 切成 53 块 ConfigMap，默认的 48 放不下）。**发现并记下：沙箱不验票据的签名**（D15 的实现：只看 `tenant_id`、`sub`、`kind`，与调用者比对，再把整张票原样交给文件端点；不看签名、受众、有效期），所以票据的真实性、一次性与有效期**只有文件端点（idp-cmi）自己验才有**；这与 Workspace 的文件端点一样，不是本期的改动。 | 业务文档里表格常见：`officecli view text` 丢掉 DOCX 的表格单元格，计划里"Office 原件直接读结构，表格是准确的"就落了空，要自己读结构。知识库要引用到页（PDF）、幻灯片（PPTX）、标题路径（DOCX）、工作表与单元格范围（XLSX）；Word 与 Excel 的文件里没有页码（分页是排版时才定的，D17 又决定不做 Office 转 PDF），所以只写显式分页符，不假装知道页码，定位靠标题路径和行号。空输出算失败、失败退出码非零，是因为 officecli 的 OOM 实测是"退出码 0、输出为空"，摄入若只看退出码会把空文档当成功入库。流式读与行列上限（决策人 2026-11-25：1 万行、200 列，超出的不入库并写明）让内存不随表的大小涨：见"验证"里的实测。`--markdown` 是新开关，旧的 `-o` 与屏幕模式（`--- page N ---`、12 秒、12000 字节、失败退出码 1）原样不动，因为已有的 skill、集成测试与 D17 的说明依赖它们。没有写转换器的：嵌入的图片与图表、SmartArt、页眉页脚、脚注与批注、DOCX 的 `lastRenderedPageBreak`（Word 排版后留下的页提示，不是显式分页符）、数字的显示格式（货币、小数位：写原值）、公式（只写缓存的值）、合并单元格的范围（只在 DOCX 与 PPTX 的表里保持列数）、真实 Word 文件里中文样式名以外的自定义标题样式（只认大纲级别与 `Heading N`/`标题 N`，要在真实样本上补）。 |
| D26 | **`document_export`：把成员要的文档一次做完并交付（2026-12-03；设计见平台 `docs/adr/delegated-delivery-and-export-design.md` 第 6.5 节；以下细节均为决策人委托维护方决定）**。`{markdown（≤256 KiB，format: idp-member-text）, target（format: idp-delivery，与 sandbox_export_file 的声明逐字相同，HOST 据此放入写票据）, name, format: pdf（默认）｜md}`，`readOnlyHint: false`。执行：先验票据（`files.For`，与 `sandbox_export_file` 同一个检查），再限流，再在导出专用的临时工作区里写 `in.md`，跑**一条固定的命令行** `md2pdf --export /work/in.md /work/out.pdf`（`sandbox.ExportArgv()`，没有任何模型文字进命令行；标题只取 front matter；`Egress: false`；时限取运行上限且不超过 20 秒），读出 PDF，过 `files.Check`，经与 `sandbox_export_file` 相同的 `deliveredFile` 交付，最后删工作区（连接断了也删）。`format: md`：最初不开容器直接交付，D32 起改为同一个清理器的 Markdown 输出（见 D32）。Word 不做。**只在 `IDP_SANDBOX_DOCUMENT_EXPORT=1` 时才有这个工具**（默认关；关着时工具目录与此前逐字节相同，`testdata/catalog_*.json` 是对照）；还需要 `IDP_SANDBOX_FILES_URL` 与 office 镜像，缺一个服务拒绝启动 | 沙箱的工具目录被网关钉住，多一个工具就是漂移（`driftAction` 默认 block，所有沙箱工具都会被拦）；所以默认关，由平台在同一个时段里重新发现、四眼审批、授权、发布。模型的文字只以文件内容进入容器，而不是命令行，所以没有注入面 |
| D27 | **导出的容量：单独的池，不占成员的 8 个名额（2026-12-03，决策人委托维护方决定）**。导出用的临时工作区计在 `IDP_SANDBOX_MAX_EXPORTS`（默认 4，全服务同时）之内，**不计入** `MaxWorkspaces`、`MaxPerOwner`，也不占 `MaxConcurrent` 的运行位；满了回 `errorCode: capacity`。每个成员每分钟至多 `IDP_SANDBOX_EXPORTS_PER_MINUTE`（默认 6）次，滑动窗口，`pdf` 与 `md` 都计；第 7 次回 `errorCode: rate_limited`，不做任何工作。限流发生在验票之后、容量之前，所以没有票据的调用不消耗名额，被容量拒绝的调用消耗一次（成员一分钟内最多重试 6 次）。选"单独的池"而不是"豁免"，是因为豁免会让一个成员的导出把别人的工作区位置占满，单独的池把最坏情况限定在 4 个容器 | 成员占满 8 个工作区时仍要能交付文档（这是 28 次失败那类场景的根源之一）；池的大小是运维量 |
| D28 | **导出的 `errorCode`（2026-12-03，决策人委托维护方决定）**：`document_export` 的每个失败都带结构化的 `errorCode`，HOST 的循环止损以它为键：`invalid_input`（参数不合法、空文本、未知 format）、`too_large`（Markdown 超过 256 KiB，或文档会超过 50 页）、`no_delivery`（没有可用的写票据：没有、别人的、读票据，或 Workspace 拒绝票据；消息文字与 `sandbox_export_file` 相同）、`rate_limited`、`capacity`、`owner_quota`（见 D40，只在其他工具里出现）、`render_failed`（md2pdf 失败、被 OOM 杀、成功却没有文件）、`render_timeout`（D40，原名 `timeout`）、`file_refused`（`files.Check` 不过）、`delivery_failed`（Workspace 没收）。md2pdf 的退出码：1 失败，2 用法，3 输入过大，4 页数超限 | 键必须稳定：消息文字可以改，代码不能随便改 |
| D29 | **`md2pdf --export`：同一个解析器的受限模式（2026-12-03，决策人委托维护方决定）**。图片（行内、引用式、独占一段的）一律成 `[图片：alt]` 占位，不读磁盘；链接显示成 `文字 (网址)`，只认 http、https、mailto，其余（`javascript:`、`file:`、`smb:`、`data:`、相对路径）只留文字、没有链接注解；原始 HTML 去掉标签（`script`、`style` 连内容去掉，围栏代码里的原样保留）；链接引用定义行去掉；页数上限 50，在 `showPage` 里检查（第 51 页刚排版就中止，退出码 4，不留文件），超限是**拒绝**而不是截断；表格最多 200 行、12 列，超出的丢弃并在表尾写一行"已省略 N 行/列"；列表与引用嵌套最多 6 层（更深的列表按最深一层排，更深的引用当作正文）；输入超过 262144 字节退出码 3；`--title`、`--landscape` 在此模式下是用法错误。会大量回溯的行内正则不另做防护，靠运行的 20 秒时限兜底（实测 `[a](` 重复 60000 次会超时），失败时输出文件只有写完才改名，所以不留半个文件 | 一个解析器，不会有两套解析器的分歧；页数超限用拒绝，模型才知道要缩短而不是拿到被截断的文档 |
| D30 | **导出的文件名：`files.ExportName`（2026-12-03，决策人委托维护方决定）**。去掉路径部分（`/` 与 `\\`）、控制字符（含 U+0080–009F、U+2028/2029）、双向与格式字符（U+202A–202E、U+2066–2069、U+200B–200F、U+FEFF）与 `/:*?"<>|`，去掉开头的点；强制扩展名：先去掉原来的（一个点加一到五个字母或数字，所以 `v1.2 报告` 的 `.2 报告` 不算扩展名），再加 `.pdf` 或 `.md`；至多 120 **字节**（不切半个字符；用字节是因为文件系统的上限按字节，汉字 3 字节）；什么都不剩就叫 `document`。没有改 `SafeName`（`sandbox_export_file` 的行为不变） | 名字出自模型，要抵挡 `../../x.sh` 与右到左覆盖字符把 `.pdf` 伪装成别的名字 |
| D31 | **所有沙箱工具的"忙"与"容量"拒绝都带结构化的 `errorCode`（2026-12-03，决策人委托维护方决定）**。`failure()` 把 `ErrBusy` 映射为 `busy`；`ErrCapacity`、`ErrOwnerQuota`、导出池满映射为 `capacity`；导出超频映射为 `rate_limited`，放在 `structuredContent.errorCode`，**文字不变**。覆盖 `sandbox_create`、`sandbox_run`、`sandbox_delete`、读写文件、`sandbox_export_file` 等所有经过 `failure()` 的工具；`not found`、参数不合法等不带代码（它们是模型的错，HOST 按文字哈希计数）。HOST 的循环止损把这三个代码当作"不计入"（设计 6.4） | 沙箱忙或满不是模型重复犯的错，HOST 必须能认出来；文字不改，因为它已写进网关钉住的描述与已有的测试 |
| D32 | **`document_export.name` 声明 `format: idp-member-text`，`format: md` 也过清理器（2026-12-03，决策人委托维护方决定）**。`name` 是成员看得到的文字，HOST 的 D28 护栏要检查它。`md` 不再把模型的原文交出去：它走**同一个清理器**，即第二条固定命令 `md2pdf --export-md /work/in.md /work/out.md`（`sandbox.ExportArgvFor("md")`，同样无网络、同样的池、同样的限流与时限）。图片成转义过的占位 `\\[图片：alt\\]`；不是 http、https、mailto 的链接（含相对路径）只留文字；原始 HTML 标签去掉（任意标签，`script`、`style` 连内容）；其他方案的自动链接 `<javascript:…>` 变成文字；链接引用定义行去掉（目标是地址或路径时）或把冒号转义（只是文字时，`[注]\\: 见附录`），使它们都不再是定义；清理后剩下的每个 `](` 都转义成 `]\\(`，所以图案没吃掉的残片不可能和前面的 `[` 拼成链接；一行超过 1000 个字符、或有超过 60 个 `[`、反引号或 `<` 的行整体做无害化（`[`、`<`、`&` 转成实体），因为它没法既精确又线性地读。围栏代码与行内代码原样保留。这取代了"`format: md` 不需要容器"：模型文字进入成员手里的 `.md` 文件，同样要受 E1/E2 的约束（成员可能在会渲染 Markdown 的地方打开它） | 一个清理器，两种输出；原来的 `md` 路径让 `javascript:` 链接和 `<img>` 原样交给成员 |
| D33 | **预解析的正则改成线性（2026-12-03，决策人委托维护方决定）**。评审里 240 KiB 的输入让 `<!--.*?-->`、`script/style` 块与强调正则跑过 25 秒，而一个导出占着池里的名额整整 20 秒，两个成员就能把池占满。改动：注释与 `script`、`style` 块用 `str.find` 向前搜索（一次找不到就不再找；忽略大小写用只改 A–Z 的 `translate`，不改长度）；标题行末尾的 `#` 用手写的剥离而不是正则；导出模式下行内文字按 1000 个字符一块（在空格或换行处切）逐块处理，一块里 `*`、`_`、`~` 超过 40 个就不套粗体斜体，`[`、`<` 超过 60 个或反引号超过 60 个就不解析链接图片与代码（照原样显示）；front matter 的每行只看前 600 个字符；一个段落分成每段至多 3000 字符的几个段落排版，列表项、表格单元格（1500）、标题（500）超长就截断并以 `…` 结尾，代码行截在 1000 个字符；超过 100 个字符没有空格的\"词\"可以在任意位置断开（像中文那样）。测试：十几种 256 KiB 的对抗输入，`--dump --export` 与 `--export-md` 各在 2 秒内结束，十种输入在容器里排成 PDF 或被拒绝都在 20 秒内（原来的 `[a](`×60000 从跑几分钟变成不到一秒，所以\"灾难性回溯靠超时兜底\"一句（D29）作废：超时仍是最后一道防线，但不再有已知的输入会用到它） | 池的名额是共享的，一个导出占满 20 秒就是对别人的拒绝服务 |
| D34 | **标题只取 front matter（2026-12-03，决策人委托维护方决定）**。导出模式去掉"第一个标题、文件名"的回退，没有 `title:` 就没有标题（与 `--help` 的说明一致）；标题去掉 C0、C1 控制字符、Unicode 的 Cf（含双向与零宽）、Cs、Co、行与段分隔符，至多 200 个字符 | 标题是 PDF 的元数据，会出现在成员的阅读器标题栏；右到左覆盖符、BEL、ESC 不该到那里 |
| D35 | **先占池里的名额，再记限流（2026-12-03，决策人委托维护方决定）**。`RunExport` 先取导出池的名额（满了回 `capacity`，不记次数），再记成员这一分钟的次数（超了回 `rate_limited` 并还回名额）。原来的顺序（先记次数）会让池满时被拒绝的重试吃掉成员每分钟的 6 次；改后 D27 里"被容量拒绝的调用消耗一次"一句作废。`AdmitExport` 已删，`pdf` 与 `md` 都经 `RunExport` | 池满是别人造成的，不该算在这个成员头上 |
| D36 | **链接引用定义只在目标像地址时才去掉；链接文字里的链接是文字（2026-12-03，决策人委托维护方决定）**。`[注]: 见附录` 这样的话不再被当成引用定义丢掉：只有目标是带方案的地址、以 `/`、`.`、`#` 开头的路径、或 ASCII 里含 `.` 或 `/` 的词，并且后面最多跟一个带引号的标题，才算定义。`[<https://evil>](https://good)` 这样的嵌套只生成外层的一个注解，里层的地址作为文字显示 | 评审指出的两个内容错误：丢字、多一个可点击的注解 |
| D37 | **`ExportName` 去掉所有 Unicode Cf 字符（2026-12-03，决策人委托维护方决定）**，不再用固定名单（D30 的名单作废）：这覆盖 U+00AD、U+180E、U+2061–2064、U+206A–206F、U+FFF9–FFFB、标签字符、U+0600 一类的阿拉伯数字符号，以及 U+200C/U+200D（连接符；字体不支持波斯文与印度系文字，这一点没有损失）；测试遍历整个 Cf 类 | 固定名单漏掉新的和少见的格式字符 |
| D38 | **不改（评审提出，已接受）：验票据只是结构上的（2026-12-03，决策人委托维护方决定）**。渲染之前的 `files.For` 只看票据的 tenant、sub、kind，不验签名与有效期；过期或已结束的运行的票据，要等 `Put` 被 Workspace 拒绝才知道，那时已经花了一次渲染。接受它，因为限流（每成员每分钟 6 次）与池（4 个）限定了代价，而在渲染前向 Workspace 询问票据会多一个往返和一个新的失败面 | 记录在案，避免以后当作遗漏 |
| D39 | **`document_export` 只导出 PDF，去掉 `format: md` 与 `--export-md`（2026-12-08，决策人委托维护方决定；取代 D32 里关于 `md` 的部分，以及 D26 里"`format: md` 直接交付"）**。`--export-md` 是逐行清理 Markdown，而读者是按块解析的：评审用 markdown-it 证实，缩进 4 格或一个制表符的围栏让后面每一行都不被清理；转义的反引号骗过行内代码的正则；跨行的原始 HTML（`<img\nsrc=…>`）；引用块或列表项里的引用定义（`> [r]: smb://…`）。这些都让图片和 `smb://` 链接原样交给成员。删除：`md2pdf --export-md`、`sandbox.ExportArgvFor`、输入里的 `format`（输入里再出现 `format` 是未知字段，回 `invalid_input`，什么都不做）。PDF 不受影响：它由 md2pdf 自己的解析结果排版，不经过逐行清理。**将来若要 `.md` 导出，必须从解析树生成，不得逐行清理文本。** `name` 的 `idp-member-text`（D32 的前半）、行内分块与线性扫描（D33）等不变 | 逐行清理与块解析器的分歧没法穷举；PDF 只有一个解析器 |
| D40 | **两个不该算"暂时"的代码（2026-12-08，决策人委托维护方决定）**。`ErrOwnerQuota`（"…delete one first"）要成员自己动手，不是等一等就好，改为 `owner_quota`（原为 `capacity`，D31 的映射相应改：`capacity` 只剩 `ErrCapacity` 与导出池满）；HOST 把它计入。`document_export` 的渲染超时对同一份输入每次都一样，改为 `render_timeout`（原为 `timeout`），HOST 计入。`timeout` 不再使用：目前没有真正暂时的等待，需要时再引入。D28 的代码表相应更新 | 重试一个确定会失败的调用只是浪费一步；HOST 要能区分这类失败与真的暂时拒绝 |

## 3. 威胁与对应

| 威胁 | 对应 | 验证 |
|---|---|---|
| 代码联网外传数据、扫内网、访问容器引擎 | 无网络，只有回环（D2） | `TestNoNetwork`：外网、内网、本机端口、DNS 都不通，网卡只有 lo |
| 提权、写系统文件、读宿主凭据 | 非 root、无 capabilities、只读根、无套接字、环境不带凭据 | `TestRunsUnprivileged…`：uid 65534、CapEff 全 0、NoNewPrivs、seccomp 过滤、写 /etc 失败 |
| fork 炸弹 | 进程数上限 | `TestForkBombIsContained`，之后宿主和下一次运行正常 |
| 吃光内存 | 内存与交换上限，OOM 时标记 | `TestMemoryBombIsKilled` |
| 死循环 / 长时间占用 | 墙钟超时并杀死容器；调用方只能缩短 | `TestInfiniteLoopTimesOut` |
| 输出洪水 | 超过上限即终止并标记截断 | `TestOutputFloodIsCappedAndStopped` |
| 写满磁盘 | tmpfs 大小上限 | `TestDiskFillStopsAtTheQuota` |
| 读别人的工作区 | 每个工作区独立的卷；绑定到调用者（D11）；id 不可猜 | `TestWorkspacesAreIsolatedFromEachOther`、`TestAWorkspaceBelongsToItsCaller`；端到端 `other-caller-cannot-read` / `-run`、`forged-caller-…` |
| 经符号链接读镜像里的文件或越出工作区 | 读取拒绝符号链接并检查 `readlink -f` | `TestSymlinkInWorkspaceIsNotFollowed` |
| 提示词注入诱使调用方放宽约束（换镜像、改资源） | 不在输入里；网关按钉住的 schema 拒绝多余字段 | `tools_test`；端到端 `gateway-rejects-extra-field` |
| 越权调用 | 网关按角色授权（guest 只看得到只读工具） | 端到端 `guest-cannot-run`、`operator-has-no-delete` |
| 集群的 CNI 不执行 NetworkPolicy，运行其实有网络（Kubernetes 后端） | 服务启动时用一个与运行同标签的 Pod 去连 API 服务器，连得上就不启动（D20） | `internal/kube` 的 `TestNetworkProbeIsAPodLikeARunAndSaysWhatItCouldReach`；真实集群 `tests/kube` 的 `TestNetworkProbeOnARealCluster` |
| 沙箱网络上的别人不经网关、自称某个调用者 | 调用者取自网关签名的断言：为本服务、为这次请求、一分钟内、只收一次（D18） | `internal/mcp` 的 `TestTheGatewaysAssertionIsAccepted`（网关签出的真实断言）、一致性向量的每个用例（`TestEveryCaseOfTheCallerAssertionVectorsComesOutAsTheFileSays`）、`TestForgedAndMalformedAssertionsAreRefused`、`TestTheServerTakesTheCallerFromTheAssertionOnly`；端到端 `direct-call-without-the-gateways-signature-refused` |
| 一个租户的代码经出口到达只批给别的租户的主机 | 代理按运行凭据里的租户选白名单；凭据由服务签，只在这次运行的网络上、在运行的时间内有效；没有凭据或凭据不对一律 407（D21） | `internal/egress` 的 `TestEachTenantReachesItsOwnAllowList`、`TestACredentialSaysTheTenantOnTheRunsNetworkUntilItExpires`、`TestWithoutAKeyEveryRunGetsTheOneList`；`internal/tools` 的 `TestARunCarriesTheCallersTenant`；真实容器 `TestEgressAllowListIsTheTenantsOwn`、`TestEgressKeyOnOneSideOnly` |
| 要了网络的运行绕过代理，直连集群或外网（Kubernetes 后端） | 带出口标签的 Pod 只被放行到代理的 Pod 的一个端口，没有 DNS；别的运行不接受任何入站；服务启动时用同标签的 Pod 验证它连不上 API 服务器（D22） | `internal/kube` 的 `TestAnEgressRunIsLabelledAndToldTheProxy`、`TestOnlyARunThatAskedGetsTheNetworkLabel`、`TestEgressProbeIsAPodLikeAnEgressRun`；`tests/deploy` 的 `TestEgressRunsReachTheProxyAndNothingElse`；真实集群 `tests/kind/egress.sh` 的 `cannot-go-around-the-proxy`、`no-dns-in-the-run`、`egress-runs-cannot-reach-each-other`、`run-without-egress-cannot-reach-the-proxy`、`service-refuses-to-start-when-egress-runs-reach-more-than-the-proxy` |
| 代理被用来到达集群内网或运维的内网（Kubernetes 后端） | 代理自己拒绝私网等地址（D13）；代理的 NetworkPolicy 只放行公网地址，与前者互不依赖（D22） | `tests/deploy` 的 `TestEgressProxyTakesOnlyEgressRunsAndReachesOnlyPublicAddresses`；真实集群 `proxy-cannot-reach-the-cluster-even-when-a-list-says-so`（代理的地址检查被关掉、名单里写着 API 服务器，仍然到不了） |
| 用别人的文件票据取文件，或把文件交到别人那里 | 票据的租户与主体必须是这次调用的调用者，种类必须对（读 / 写），否则不发往 Workspace；Workspace 再验签名、受众、过期与运行（D15） | `TestTransfersRefuseOthersTicketsAndForbiddenFiles`、`internal/files` 的 `TestTicketsAreTheCallersAndOfTheirKind` |
| 经文件进出带入或带出宏、可执行文件、压缩炸弹 | 类型白名单、拒绝带宏格式与 `vbaProject.bin`、魔数、部件数 / 解压大小 / 压缩比上限（D15） | `TestCheckRefusesWhatThePlatformDoesNotMove` |

## 4. 实现中发现的

- **归档 API 写不进 tmpfs 卷**：先用 `docker cp` 写文件，运行时文件不在。卷在没有容器挂载时被卸载，即使有运行中的容器，`cp` 也写到了卷驱动之外。改为经标准输入写入（D5），并让一个锚容器持有卷（D4）。
- **经网关的上游需要进注册服务的主机白名单**（`IDP_ALLOWED_UPSTREAM_HOSTS`、`IDP_PRIVATE_UPSTREAM_HOSTS`）：沙箱是私网主机，开发拓扑的覆盖文件里已加。
- 日志驱动不能设为 `none`（读不到输出）；用 `json-file` 并限制为 1 MiB。
- **日志不能原样搬文件**（阶段 1 发现）：`sandbox_read_file` 原来从容器日志取 `cat` 的输出，而 `json-file` 日志驱动按行存为 JSON 字符串，非 UTF-8 字节会被替换，超过 1 MiB 还会轮转丢掉前面的部分。.docx 是 zip，读回来就坏了。改为在启动前附着容器（`stdin=0` 时只要输出），从附着流读，帧格式与日志相同，不经日志驱动（`TestBinaryFilesMoveUnchanged`：3 MiB 随机字节含 NUL、CRLF、非法 UTF-8，进出不变）。

## 5. 限制（没有做的，以及为什么）

- **runc 共享宿主内核**：加固挡不住内核漏洞。生产应使用 gVisor 或 Kata。Docker 后端的 `IDP_SANDBOX_RUNTIME=runsc` 实测过（见下，含文件进出与 office 档位）；`IDP_SANDBOX_RUNTIME=kata` 只有代码、没有实测（Kata 只在 Kubernetes 后端测过）。默认值仍是守护进程的默认运行时，也就是 runc：换运行时是运维的一行配置，不是默认行为。
- **服务需要容器引擎套接字，那等于宿主的 root**。开发拓扑挂载 `/var/run/docker.sock`；生产应在专用节点、虚拟机或 rootless 引擎上运行，或加套接字代理限制 API；或用 Kubernetes 后端（D12），那里服务账号的权限就是一个 Role。
- **身份这一跳的签名要配置才有**（D18）：没设 `IDP_SANDBOX_CALLER_KEYS_FILE` 时，网关转发的身份没有签名，沙箱靠"只有网关能到达它的私网"相信网关（idp-mcp D43），网络策略就是边界。设了之后仍有三件事没做：公钥靠运维放文件，没有自动轮换；`jti` 表在内存里，重启后的一分钟内同一个断言能再用一次（重启同时清空工作区，所以能重放的只是对空沙箱的调用）；连接可以是明文 HTTP，断言不防窃听。Kubernetes 清单里这两项配置是注释掉的，没有在集群上验证过：`tests/kind/check.py` 不经网关、直接带一个调用者调用沙箱，接上签名需要它自己会签。
- **出口代理按主机名放行**（D13；两个后端都有，Kubernetes 见 D22）：白名单可以按租户分（D21），不按人或角色分。代理能看到并记录目标主机，看不到 HTTPS 的内容；放行的主机若允许上传，就能被用来外传工作区里的数据，所以白名单应当只列只读来源。
- **Kubernetes 后端的出口（D22）的边界**（2026-11-18，kind v0.31 单节点、Kubernetes v1.35.0、Calico v3.30.3 上实测）：
  - 凭据不绑定地址：从一个运行里带出去的凭据，过期前在集群里任何别的出口运行里都能用。和 Docker 后端一样，这需要原租户的代码主动交出凭据。凭据写在 Job 与 Pod 的环境变量里，能读运行命名空间里 Job / Pod 的人（服务账号、集群管理员）都读得到；没有放进 Secret，因为那要给服务账号 Secret 的权限。
  - 两条策略靠 CNI 在 Service 转成 Pod 地址之后按 Pod 选择器匹配。只在 Calico 上测过；别的 CNI、多节点、真实云集群没有测。
  - 没有真实的公网流量走过：测试的源站在集群里，代理为此开了 `IDP_EGRESS_ALLOW_PRIVATE`，另加一条策略放行到源站。"代理只到公网的 443 / 80"这条规则有清单检查，也有一项实测（名单里写了 API 服务器，代理仍然到不了），但没有一次请求真的到过公网主机。
  - 代理的出站策略排除的是常见的私网段：集群的 Pod、Service、节点网段若不在其中，要运维自己加。只有 IPv4 规则，IPv6 目的地到不了。
  - 启动探测只在启动时做一次，只连 API 服务器一个地址（与 D20 相同）；`IDP_SANDBOX_NETWORK_CHECK=off` 时这一步也不做。它让服务的启动多约 6 秒（实测：D20 的探测结束到出口探测结束 6.0 秒）。
  - 改名单会滚动代理的 Pod，正在进行的连接会断。代理没有状态，可以多副本，但只测过一个副本。
  - gVisor 下的出口只经平台仓库的 `tests/kind/full.sh`（PATH L，`SANDBOX_RUNTIME_CLASS=gvisor`，2026-11-18）走过：名单内的主机通，名单外 403，绕过代理直连不通，不要网络的运行连不到代理。本仓库 `tests/kind/egress.py` 的 26 项没有在 gVisor 下跑。Kata 下没有测。
  - 平台的 Kubernetes 清单（平台仓库的 `deploy/kubernetes/full`）已引用 `deploy/kubernetes-egress`（2026-11-18）。出口经网关的端到端由平台的 `tests/kind/full.sh` PATH L 在 kind + Calico 上走过：成员的令牌按 HOST 的方式换成网关的令牌，从网关调用工具；不经过 HOST 和模型。本仓库的 `tests/kind/egress.py` 仍是直接带调用者调用沙箱。
- **按租户的出口（D21）没有做的**：
  - 租户的真实性来自转发的调用者。没有配网关签名（D18）时，能到达沙箱端口的任何东西都能自称任何租户，也就能用任何租户的白名单；按租户分白名单的部署应同时配 D18。
  - 凭据只约束"哪张名单"，不约束名单里的主机能做什么：同一租户的两个人到得了同样的主机，能上传的主机仍然是外传通道。
  - 凭据可以被运行里的代码读到并带出去。它在过期前、在代理地址相同的另一个运行网络上仍然有效（Docker 会把刚释放的网段再分出去）。这需要原租户的代码主动把凭据交出去，而那样的代码本来就能替别人取回任何它到得了的内容，所以没有再加一次性或与容器绑定的校验。
  - 名单是代理启动时读的文件，改了要重启代理；没有管理接口，也没有让租户管理员自己维护名单的界面。
  - 客户端必须把代理地址里的用户名和密码作为 `Proxy-Authorization` 发出去，否则得到 407。实测的只有 Python 的 urllib（明文与 CONNECT）和 Go 的 net/http；requests、pip、curl、wget 按它们的文档也这样做，没有在运行镜像里逐个试。
  - 开发拓扑的 `--profile egress` 只渲染检查过配置，没有随 `deploy/e2e.sh` 跑；平台的 compose（平台仓库的 `deploy/compose/platform.yaml`）与 Kubernetes 清单都已接出口代理（2026-11-18），平台验收的 PATH L 在两边各走一遍：从网关调用，源站是本机的容器或集群里的 Pod，代理为此开了 `IDP_EGRESS_ALLOW_PRIVATE`，没有公网流量。
- **加固运行时的实测情况（2026-11-06）**：
  - **gVisor（runsc 20260126.0，`kvm` 平台）**：Kubernetes 后端在 kind 上 22 项集群检查全过，整平台 PATH D 也过——但那次的内存炸弹是靠超时过的：kind 用 systemd cgroup 驱动，runsc 没开 `systemd-cgroup` 时把 Pod 的 cgroup 路径当成目录名，沙箱跑在 Pod 的 cgroup 之外，运行的内存与 CPU 上限都没生效（256 MiB 的 Pod 分配 2 GiB 不被杀）；开了之后沙箱回到 Pod 的 cgroup，但整个沙箱在 pause 容器的 cgroup 里，kubelet 只给容器关 swap，节点有 swap 时炸弹会先换进 swap（5 次里 2 次拖了 10–17 s 才被杀），所以 `tests/kind/gvisor.sh` 同时给所有 Pod 关了 swap，之后内存炸弹 4.5 s 被 OOM 杀掉，`check.py` 也改成超时不算通过；Docker 后端 20 个隔离测试全在 runsc 下，全过（`tests/integration/gvisor.sh`，docker-in-docker，容器用宿主 cgroup 命名空间时 runsc 能应用 cgroup：内存炸弹被限额杀掉，fork 炸弹耗尽进程数上限、整个沙箱被杀；`CGROUPS=0` 退回 `--ignore-cgroups` 时上限不生效、靠超时挡住）。默认的 `systrap` 平台在这台 WSL2 上起不来（最新 20261102.0：`creating process: out of memory`；20260126.0：`failed to create a syscall thread`），`kvm` 与 `ptrace` 可用，根因没有查；这个环境里所有进程（含节点的 PID 1）都带一个 seccomp 过滤器，可能相关。gVisor 的 `--pids-limit` 数的是沙箱自己的宿主线程，16 起不来，64 可以。与 runc 的差别：`/proc/self/status` 没有 `NoNewPrivs` 与 seccomp 行，写只读根得到 EACCES，`--network none` 的沙箱连回环网卡都没有（更严），Docker 内置 DNS 在其网络栈里不生效（出口代理的地址因此按 IP 给）。
  - **gVisor 下的文件进出与 office 档位（2026-11-17 补测）**：上面的 20 个用例是文件通道（D15）与 office 档位（D14、D16、D17）之前测的。`tests/integration/gvisor.sh` 现在在给了 `IDP_SANDBOX_OFFICE_IMAGE` 时把 office 镜像也装进 docker-in-docker，并按 release 的 sha512 校验下载的 runsc。同一台机器、runsc 20260126.0、`kvm` 平台、宿主 cgroup 命名空间：24 个用例全部通过、没有跳过的，共 92 秒。新增的四个：`TestBinaryFilesMoveUnchanged`（3 MiB 随机字节进出不变，3.7 s）、`TestOfficeDocumentsInTheOfficeProfile`（.NET 单文件二进制在 gVisor 里新建、修改、校验 Word / Excel / PowerPoint，16.4 s）、`TestOfficeDocumentsRoundTrip`（6.1 s）、`TestPDFAndMarkdownRoundTrip`（7.0 s）。所以"成员的文件进出沙箱"这条路径可以整条跑在 gVisor 上，代价是服务仍然要容器引擎套接字。没有测的：这四个用例在 `systrap` 平台和真实（非嵌套）节点上的表现；平台的 compose 没有装 runsc，PATH J 仍在 runc 上。
  - **Kata（4.3.1，Go 运行时 + Cloud Hypervisor）**：Kubernetes 后端 22 项全过（`tests/kind/kata.sh`），客户机内核 6.18.56；内存型 `/tmp` 在客户机里没有大小限制，写满撞 Pod 内存上限被 OOM 杀，而不是 ENOSPC。QEMU 在这台机器（WSL2 嵌套 KVM）上客户机一启动就崩；Rust 运行时需要节点里没有的 D-Bus。
  - **性能（Python 3.12，同机）**：docker 上 runc 对 runsc：CPU 密集相同；4000 个小文件读写 0.07 s 对 0.15 s；10 万次 `stat` 0.06 s 对 0.55 s；300 MB 内存触碰 0.12 s 对 0.49 s；容器启动 340 ms 对 640 ms。Kubernetes 上 runc / gVisor / Kata：Pod 从创建到完成约 3.7 s / 5–8 s / 8 s；4000 个小文件 0.18 / 0.17 / 2.5 s（Kata 走 virtiofs）；`stat` 0.06 / 0.56 / 0.05 s；300 MB 内存触碰 0.12 / 0.5 / 0.55 s。
  - **没有验证的**：PVC 容量是否被存储驱动执行（kind 的 local-path 不执行；云块存储的卷大小本身就是上限）、镜像摘要锁定与私有仓库拉取、生产 CNI 的行为、真实（非嵌套）云节点上的 gVisor / Kata。**部署的集群必须有执行 NetworkPolicy 的 CNI**（kind 默认的 kindnet 在 CI 里没有拦住运行 Pod 的出站，验证用 Calico），否则"无网络"不成立。D20 起服务启动时自己探测一次，2026-11-17 实测：kind v0.31 自带的 kindnet（kindnetd v20251212-v0.29.0-alpha）上，全拒策略已经应用，与运行同标签的 Pod 仍然连得上 API 服务器（10.96.0.1:443），探测报告"连得上"，服务不会启动；Calico v3.30.3 上同一个探测 6.6 秒后报告"连不上"，服务启动，日志有一行 `run pods are cut off from the network`。`Pids` 无法按 Pod 设置（交给 kubelet 的 `podPidsLimit` 或 gVisor）；stderr 在超时被杀时丢失；每次文件操作启动一个 Pod（秒级）。
- **Kubernetes 后端搬文件的代价与边界**（D19；2026-11-17 在 kind v0.31 单节点上实测，WSL2）：
  - **慢**：每一步是一个 Job，Pod 启动就要 3 秒左右。runc：3 MiB 以内的文件写入 3–4 秒、读回约 3 秒（一个 Job）；25 MiB（上限）写入 5.4 秒、读回 18.9 秒（1 个报大小的 Job 加 9 个读块的 Job，3 个并行）。gVisor：25 MiB 写入 6.1 秒、读回 20–21 秒。Kata（Cloud Hypervisor，客户机内核 6.18.56）：8.0 秒、27.8 秒。网关默认 60 秒的调用超时之内，但余量不大；节点更慢或文件上限调大时要一起调 `IDP_CALL_TIMEOUT`。
  - **导入时 etcd 里短暂放着整份文件**：25 MiB 是 27 个约 1 MB 的 ConfigMap，Job 结束即删；大文件的写入在一个服务实例内串行，所以同时最多一份。
  - **导出依赖 kubelet 的日志文件上限**：每块 3 MiB 是按默认的 `containerLogMaxSize` 10 MiB 定的。上限调小了的节点会在一块之内轮转日志而丢数据；拼回后的 SHA-256 对不上，报"文件在读的过程中变了"，不会把坏文件交给成员，但那样的节点上大文件导不出来。
  - **读的过程中文件不能变**：没有快照。一次运行在导出期间改写了同一个文件，导出报错，agent 重试即可。
  - **没有测的**：多节点与真实云集群；PVC 满了时的行为（kind 的 local-path 不执行容量）；平台的 kind 清单还没有把文件通道接起来（Workspace 内部监听的 Service、沙箱到它的 NetworkPolicy、网关重新发现两个新工具，`deploy/kubernetes` 里只有注释掉的配置），所以经平台的 PATH J 仍只在 compose 上走过。
- **启动探测（D20）只说明启动那一刻**：只连 API 服务器一个地址，只在启动时做一次。之后有人删了策略、换了 CNI，服务不会知道；到外网、到别的 Pod 的连接由同一条策略管，但没有逐个去探。辅助镜像没有 `nc` 时 `enforce` 下服务不启动。
- **单实例、内存里的工作区**：重启即清空；没有跨副本的会话。
- **没有按调用者的配额与计费**：只有全局的并发与工作区总数上限。
- 只有 Python 与 Shell 两种语言；镜像里没有额外的库（要数据分析库就得由运维构建带库的镜像并配置）。
- **`sheetmap` / `sheetcheck`（D23）没有做的**：只靠空行空列切块，紧挨着的表和被杂散单元格连着的表分不开；表头是猜的；不读样式；对账只按值；已有的 `sheetskel` 不变。工具减少的是"看"的步数，不会减少模型自己写错脚本、写错目标文件、或在不必要时重做的步数。
- **知识库转换器（D25）没有做的与要知道的**：只在生成的文档上验过（官方 officecli 做的、标准库拼的、`md2pdf` 做的），**没有真实 Word/Excel/PowerPoint 文件**：Word 里别的样式命名、修订、嵌套表、文本框的各种写法、带公式与数字格式的工作簿，都要在 KB0 的样本上补。`pdftext` 的阅读顺序取决于 PDF 的内容流（见 kb3-step1-measurements 5.1），表格没有行列关系（`--layout` 才有），所以 PDF 的表格不是 Markdown 表。Excel 的行号列是转换器自己加的，不是单元格。内存上限靠 `RLIMIT_AS`，gVisor 下是否一样没有量。PDF 没有做内存上限（pypdf 一页一页读，实测很平），超了会被运行的限额杀掉（退出码 137，没有输出文件）。
- **PDF 与 Markdown（D17）没有做的**：扫描件（没有文字层的页）读不出文字，没有 OCR。Word / Excel / PowerPoint 不能转成 PDF：officecli 的 `view … pdf` 回答"No exporter plugin found"，镜像里没有导出插件，也没有装 LibreOffice，它能否在一次运行的限额内工作没有测过。`md2pdf` 没有斜体（字体没有斜体字形，斜体按正体排），不认脚注、定义列表与 HTML 块，图片只收本地的 PNG / JPEG；段落里几种字体混排时，行首偶尔会出现逗号、句号。`pdftext` 不认列与列之间的关系，表格要靠 `--layout` 保住每一行。

## 6. 验证

- Kubernetes 后端（D12）：`internal/kube` 的单元测试（假 API 服务器：成功与 stdout / stderr 分离、非零退出、DeadlineExceeded、本地超时、OOMKilled、输出截断、工作区不存在、取消与出错时的清理、Job 安全字段逐项断言、ConfigMap 写文件的形状、符号链接的退出码映射、清扫只动本 owner、TLS 与 CA）；`tests/deploy` 检查清单（命名空间、Role 恰好是后端用到的权限、运行命名空间全拒网络、配额、加固）；**真实集群**：CI 的 `kubernetes` 任务在 kind（Calico）上应用清单并经端口转发跑 `tests/kind/check.py`（21 项：工具、运行 Pod 的安全字段由集群自己报告、外网 / API 服务器 / 沙箱服务连不上、无服务账号令牌、内存炸弹被杀、死循环超时、输出上限、`/tmp` 配额、别的调用者得到"不存在"、无身份被拒、删除后命名空间里什么都不剩）。
- Kubernetes 后端的文件进出与启动探测（D19、D20，2026-11-17）：`internal/kube` 的单元测试（假 API 服务器加一个按脚本行事的假 shell）：7 MiB 多的随机字节含 NUL、非 UTF-8、CRLF，进出不变，ConfigMap 的个数、大小、标签与 projected 卷的形状逐项断言，全部清理；小文件只用一个 Job；文件在读的过程中被改写或截短都报错；超过上限不碰集群；工作区满时报"满了"且不留 ConfigMap；探测 Pod 的标签与一次运行相同、不挂工作区、同样加固。**真实集群**（`tests/kind/transfer.sh` 跑 `tests/kube`：以 `deploy/kubernetes` 的服务账号、它的 Role 和运行命名空间的配额运行后端）：0 字节、6 字节、恰好一个 ConfigMap、多一个字节、超过一个日志块、25 MiB 六种大小进出逐字节相同；一次运行自己生成的 5 MiB 文件读回后 SHA-256 与运行里算的相同；指向 `/etc/passwd` 的链接、指向工作区内文件的链接、目录、不存在的文件都拒绝；两个 12 MiB 的文件同时写入都成功；结束后运行命名空间里没有留下 Job、Pod、ConfigMap、PVC。在 runc（kindnet 与 Calico 各一个集群）、gVisor（断言运行看到 4.4.0 内核）、Kata 下各跑通一遍。同一个 Calico 集群上 `tests/kind/smoke.sh` 的检查全过（22 行 PASS，服务以探测 `enforce` 启动）；其中"删除后什么都不剩"原来固定等 3 秒，这次机器负载高时 Pod 还在终止而失败了一次，改成最多等 20 秒。CI 的 `kubernetes` 任务加了 `transfer.sh` 这一步。
- 调用者的签名（D18，2026-11-17）：`internal/mcp` 的四个测试，用的是 idp-mcp 的签名器在固定时刻为一个固定请求签出的断言，请求与摘要同时钉在 idp-mcp 的 `TestRequestDigestIsTheOneUpstreamsCompute` 里；`bash deploy/e2e.sh` 给网关一把每次新生成的密钥、给沙箱公钥，原有的检查全部经签名的路径通过，再从沙箱所在的网络直接发一个不带签名的调用，确认得到 403、沙箱日志里有拒绝记录、`tools/list` 仍然可用。平台的 compose（`deploy/compose/platform.yaml` 与 PATH D）已接上同样的配置，但写完后没有重跑整套验收（那会重建正在运行的平台）。
- 单元（`make test`，`-race`）：MCP 准入规则（版本、批处理、遗留方法、头部不一致、`_meta`）、工具的参数严格性、错误不泄露内部细节、每个工具有网关能钉住的 schema。
- 知识库转换器（D25，2026-11-25）：
  - `internal/office/ooxml2md_test.go` 加 `testdata/genoffice.py`（标准库拼的 DOCX、PPTX、XLSX，文字是编的）：标题层级（大纲级别、`Heading N`、`标题 N`、`basedOn`）、列表与嵌套、合并单元格的表、显式分页符（含段落中间的）、内容控件、文本框只出现一次、删除的文字不在；幻灯片按演示顺序而不是文件名；工作表的范围、隐藏的表、空表、行号、日期、共享字符串；文档里写的 `<!-- page: 99 -->` 等被改写、伪造不了；行与列上限与 `truncated` 的说明；**12 万行的表流式读，进程内存不过 100 MB（上限设为 256 MB）**；退出码与不留文件：损坏的 zip（4）、不是 zip（4）、XML 不合法（4）、旧二进制文件（3）、`.doc`（3）、没有正文（6）、5000 层内容控件（5）、一个 300 MiB 的文本节点（5，内存上限）、输出上限（5）、不存在的文件（1）、用法（2）；以及"写出的标记只有约定的那几种"。
  - `tests/integration/converters_test.go`（真实容器，办公镜像，256 MiB、60 秒的运行，需要 `IDP_SANDBOX_OFFICE_IMAGE`）：officecli 做的 DOCX（标题、表）、PPTX、XLSX 经 `ooxml2md`；`md2pdf` 做的 PDF 经 `pdftext --markdown`（40 章、页标记数）；混合页的 PDF 标出没有文字的页；扫描件（6）、有密码（3，给了密码则 0）、截断的 PDF（4）、不存在的文件（1）、页码超范围（2）都不留文件；**12 万行的表在 256 MiB 的运行里成功并带 `truncated` 说明**（officecli 在同样的限额下被杀）；300 MiB 的炸弹得到 5 而不是被 OOM 杀掉。
  - **实测**（2026-11-25，本机 WSL2，docker runc，办公镜像在 sandbox 的限制下；每个文件重复 3 次，范围很小，所以写一个数；机器同时有别的任务，负载 1.9–4.1）。时间是转换命令的墙钟，内存是该进程的 `ru_maxrss`：

| 文档（全是生成的） | 大小 | 命令 | 耗时 | 内存 | 输出 |
|---|---|---|---|---|---|
| DOCX 7 章（officecli 做） | 10 KB | `ooxml2md` | 0.05 s | 19 MB | 10.9 KB |
| DOCX 75 章（约 50 页） | 44 KB | `ooxml2md` | 0.08 s | 19 MB | 118 KB |
| DOCX 300 章（约 200 页） | 160 KB | `ooxml2md` | 0.20 s | 19 MB | 475 KB |
| PPTX 10 页 / 80 页 | 22 KB / 114 KB | `ooxml2md` | 0.05 s / 0.06 s | 19 MB | 3.8 KB / 30 KB |
| XLSX 200 行 | 14 KB | `ooxml2md` | 0.06 s | 19 MB | 18.9 KB |
| **XLSX 12 万行** | 5.9 MB | `ooxml2md`（officecli 是 5.8–6.0 s、**736 MB**） | 2.8 s | **19 MB** | 962 KB（前 1 万行） |
| **XLSX 100 万行** | 45.9 MB | `ooxml2md` | 27 s | **19 MB** | 955 KB（前 1 万行） |
| PDF 5 / 50 / 200 页 | 45 KB / 135 KB / 434 KB | `pdftext --markdown` | 0.13 / 0.35 / 1.09 s | 36 / 36 / 37 MB | 6.3 / 69 / 279 KB |
| PDF 三页，其中一页是 24 MiB 的噪点图 | 23.8 MiB | `pdftext --markdown` | 0.13 s | 83 MB | 99 字符，第 2 页标 `no-text` |

  内存不随表的大小涨（12 万行与 100 万行一样是 19 MB，开头的版本没有清空父节点时，100 万行是 103 MB，已改）；表越大只是第一遍扫描越久（约 27 秒每百万行，两遍）。所以摄入的运行时限由"最大的表的扫描时间"和"最大的 PDF 的页数"定，不由内存定：300 秒容得下百万行的表加余量；真实的复杂 PDF 每页要慢一两个数量级（见 kb3-step1-measurements 4.1），那要在真实样本上重量。
- `sheetmap` 与 `sheetcheck`（D23，2026-11-19）：`internal/office/sheets_test.go`，用测试里构造的工作簿（不含任何业务数据），只用标准库：一张表里三个块（并排、上下）与合并标题、合并表头、三万行（时间上限）和一万个块的 stdout 上限、共享字符串与内联字符串、公式缓存值、日期、制表符与换行的转义、导出的往返（按行号字段号读回与构造的单元格逐个相同）、隐藏表、空表、单列文本、外部链接与宏（只报告）、读不了的文件；`sheetcheck` 在好的产物、重叠合并、文本数字、缺块上的输出，两个方向的对账（源到产物、产物到源）、没有 officecli 时报"NOT RUN"、validate 失败时仍退出 0、源为导出目录；`sheetskel` 的旧输出不变。`deploy/office/build.sh` 构建后在与运行相同的限制下让两个工具在 officecli 生成的工作簿上各跑一次。
- PDF 与 Markdown（D17，2026-11-17）：`internal/office` 的 `TestMd2pdfReadsMarkdown`（Markdown 读成什么结构，逐字段比对）与 `TestPdftextReadsItsArguments`（页码范围、截断不切坏字符、退出码），只用标准库，CI 里跑。构建脚本在与运行相同的限制下把一份带中文和表格的 Markdown 排成 PDF 再读回，读不回则构建失败。`tests/integration` 的 `TestPDFAndMarkdownRoundTrip`（真实容器，默认限额 256 MiB、20 秒）：Markdown 进，PDF 出并通过文件检查，再进来读回，表格每行完整；带密码的、只有图片的、被截断的文件各有各的说法。同样限制下实测：8,000 行 × 10 列的表格排成 308 页用 4.5 秒、峰值 164 MiB，读完这 308 页 3.8 秒；读了不是本镜像写的 PDF（freedesktop 的 shared-mime-info 规范 19 页，另一个项目生成的中文对账单 3 页）；排出的页面渲染成图片看过（标题、粗体、嵌套列表、对齐的表格、代码块、图片、14 列的横向表格）。镜像增大 83 MB（库 62 MB、字体 21 MB）。真实模型经平台的验收见平台 ADR-0002 第 12 节。
- 真实容器（`make test-integration`，20 个用例（含出口的 4 个：只到白名单、不能绕过代理、并发运行互相看不见、未配置时被拒；含内核断言：gVisor 下代码看到 4.4.0））：上表的每一项，加运行间文件保留、一次一个运行与容量上限、删除与回收、非法请求。
- 按租户的出口（D21）：`internal/egress` 的单元测试（凭据：签发与校验、换了声明、截短签名、换密钥、过期、换地址；租户文件：自己的名单与端口、空名单、空文件、未知字段、通配写法、端口范围；代理：各租户各自的名单、没列出的租户与没有租户的调用者用默认、没有凭据 / 乱写的密码 / 过期 / 别的网络的凭据都是 407、明文转发时凭据不到目标、日志有租户与工作区而没有凭据）；`internal/tools`：运行带的是转发来的调用者的租户，自己写 `tenant` 参数被拒；真实容器（runc 与 gVisor 各一遍）：三个租户各到各的、列出而为空的什么都到不了、去掉凭据或自己编一个都是 407、密钥只配一边时的两种结果；另用构建出的服务与代理镜像、三个租户的调用手工跑过一遍，代理日志逐条记着租户。
- Kubernetes 后端的出口（D22，2026-11-18）：`internal/kube` 的单元测试（假 API 服务器）：出口运行的 Job 与 Pod 模板都带标签，四个代理变量是同一个地址，凭据能被代理的校验接受、租户与有效期正确；没要网络的运行、文件操作、D20 的探测都不带标签也没有代理变量；没配代理或 Service 解析不到时不碰集群就拒绝；无密钥、双栈、仅 IPv6、直接写地址四种代理地址；配不通的配置在构造时被拒；出口探测的 Pod 与出口运行同标签，两个目标各自的结果、答不全、Service 找不到时的行为。`internal/egress`：不带地址的凭据在任何地址上有效、仍会过期、仍认密钥，带地址的凭据不能被改成不带地址的。`tests/deploy`（现在随 `make test` 跑）：叠加层的每个文件都被引用、目录里没有密钥；两条策略的选择器恰好是后端打的标签、对端与端口各只有一个；代理的出站排除了代理自己会拒绝的每一类地址；代理加固、无 API 凭据、必须有密钥与名单文件；服务拿到的代理地址就是那个 Service，两边挂的是同一个 Secret；发布的名单为空。**真实集群**（`tests/kind/egress.sh`，CI 的 `kubernetes` 任务在 `smoke.sh`、`transfer.sh` 之后跑）：应用叠加层，换上测试名单（两个租户各一个集群内源站，第三个租户的名单写着 API 服务器），经端口转发以四个租户的调用者跑 `tests/kind/egress.py`，26 项全过：自己名单里的主机经 urllib 与 CONNECT 都到得了，别的租户的主机与名单外的主机是 403，没列出的租户用默认名单（空），去掉凭据或自己编一个是 407；直连源站的 Pod 与 Service、API 服务器、沙箱服务、外网、集群 DNS（TCP 与一次 UDP 查询）全部不通；没要网络的运行连不上代理；两个同时进行的出口运行互相连不上；代理日志按租户记着放行与拒绝、没有凭据；服务的启动日志有出口探测通过的一行。之后加一条把出口运行放到任何地方的策略并重启服务：服务报出原因、不就绪；删掉后恢复。另做过一次对照（不在脚本里）：把两条策略都放宽，同样的探测变成直连 API 服务器成功、DNS 有应答、经代理到 API 服务器是 200；恢复后又全部不通。回归：同一个集群上 `tests/kind/smoke.sh` 的 22 项、Docker 后端的出口集成测试仍然全过。
- 经网关（`bash deploy/e2e.sh`）：真实的 idp-mcp 注册服务与网关、PostgreSQL；注册、发现（6 个工具）、评审、授权（operator 与 guest 两个角色）、API Key、发布、部署；再经网关创建工作区、写文件、运行 Python 读取并计算、读回结果；恶意代码被挡住；网关拒绝非法参数；越权被拒；调用记录进了注册服务且不含代码原文。

## 反向验证与细节（D24，Happy Eyeballs）

**为什么。**idp-sandbox 的出口代理对一个名字检查完所有地址后，原来按解析器给的顺序一个接一个地拨。在 IPv6 不通的网络里，第一个地址若是 IPv6，就要等它超时才轮到 IPv4。真实的例子是 www.fedex.com（解析结果先给 2600:1417:… 的 IPv6 地址）：在没有 IPv6 路由的网络上，IPv6 超时，IPv4 0.5 秒就答。

**做法。**`dialRace(ctx, dial, ips, port)`（`internal/egress/dialrace.go`；三个仓库各抄一份，不共享代码，与地址规则一样）：先交错地址族（RFC 8305 第 4 节；族内保持解析器的顺序；从哪个族开始由下面的地址族设置定，默认 IPv4），第一次尝试立即开始；一次尝试在 `connectionAttemptDelay`（250 ms，具名常量）内既没连上也没失败，就在它继续的同时开始下一个；失败的立即开始下一个（第 5 节）；先连上的赢，其余尝试被取消，晚到的连接被关闭；全部失败返回最后一个错误，调用处的错误包装与审计原因不变。拨号函数是接缝，测试注入行为。超时：`DialTimeout`（默认 10 秒）仍是整次拨号的总期限，现在是各次尝试共享的期限，不是逐个地址各自用。

**没有变的。**地址检查（有一个地址不是公网就整体拒绝，发生在任何拨号之前）、不重新解析（只拨检查过的 IP，不拨主机名）、配置了代理时只拨代理。没有做的：AAAA 与 A 并行解析（RFC 8305 第 3 节），解析仍是一次。

**反向验证（2026-11-24）。**每项去掉后，下列测试失败，恢复后全过：

| 去掉 | 失败的测试 |
|---|---|
| 不错开 | TestHangingFirst…、TestProxyTunnelsThroughTheSecondAddress… |
| 不取消落败的尝试 | TestHangingFirst… |
| 不关闭晚到的连接 | TestAConnectionThatCompletesAfterTheRaceIsClosed |
| 不交错地址族 | TestInterleaving… |
| 在放行的地址前多拨一个未检查的地址 | TestProxyTunnelsThroughTheSecondAddress… |
| 不滤掉被挡的地址 | TestProxyTunnelsThrough…、TestProxyDialsNothingWhenEveryAddressIsBlocked |

**地址族设置：`IDP_EGRESS_DIAL_FAMILY（出口代理 `idp-sandbox-egress` 的环境变量；沙箱服务自己不拨外网）`（后补，同日）。**真实检查发现一种连接竞速看不见的情况：从没有可用 IPv6 的网络读 FedEx（Akamai）香港的页面，IPv6 的 TCP 有时在 250 ms 内就连上，随后数据不通（curl -6：状态 200 之后什么都没有，直到超时；curl -4：0.24 s）。解析器按 RFC 6724 把 IPv6 排在前面，于是 IPv6 先开始、先连上、赢了，然后卡住；连接竞速只比谁先连上。所以加一个设置，取值 `prefer-ipv4`（**默认**）、`dual`（RFC 8305 原样：解析器的第一个族先拨）、`ipv4-only`、`ipv6-only`；`prefer-ipv4` 是同一个竞速，只是交错从 IPv4 开始；`ipv4-only` / `ipv6-only` 在竞速之前丢掉另一个族，一个都不剩时报与“无地址”相同的连接错误。未知值是启动错误，启动时记一行日志。**为什么默认 `prefer-ipv4`：**大陆和许多企业网络的 IPv6 连得上却会卡住，而 IPv4 几乎在所有地方都通；代价只在纯 IPv6 的网络：IPv6 的尝试晚 250 ms 才开始（这样的网络用 `dual`）。检查、不重新解析、代理都没有变。

| 去掉（地址族设置） | 失败的测试 |
|---|---|
| `prefer-ipv4` 也从第一个地址的族开始（等于 `dual`） | `TestPreferIPv4NeverLetsAStallingIPv6PathWin`、`TestEachFamilySettingGivesItsOrder`（代理一侧的 `TestProxyUsesIPv4WhenIPv6ConnectsAndThenStalls` 在这个对照下会一直等到测试超时） |
| `ipv4-only` 不丢掉 IPv6 | `TestEachFamilySettingGivesItsOrder`、`TestAFamilyWithNoAddressIsAnErrorWithoutDialing` |
| 去掉验证 | `TestDialFamilySettingIsValidated`；未知值时 `idp-sandbox-egress` 退出码 2，启动日志有 `dialFamily` |

## 反向验证与细节（D26–D30，document_export）

**限制（写进文档）。**字体只有 Noto Sans SC：没有阿拉伯文、希伯来文和 emoji（字体里没有的字形排成空白或方框），也不做双向文字的整形（从右到左的文字按逻辑顺序排出，不会倒过来）。Word 不做。

**测试先于代码（2026-12-03）。**E1–E5 的 md2pdf 测试（`internal/office/export_test.go`，在 office 镜像里真正渲染并用 pypdf 检查 PDF：文字、链接注解、图片对象）在改 `md2pdf` 之前全部失败（`--export` 是用法错误，退出码 2）；`files.ExportName` 与 `document_export` 的测试（`internal/files`、`internal/tools/export_test.go`）当时还没有被测的代码，编译不过。写完代码后全部通过。

**反向验证（2026-12-03）。**每项去掉后，下列测试失败，恢复后全过：

| 防御 | 去掉 | 失败的测试 |
|---|---|---|
| E1 | 图片不换占位文字 | `TestExportE1PicturesArePlaceholdersAndNothingIsRead` |
| E1 | 独占一段的图片仍走读磁盘的路径 | 同上 |
| E1 | 保留链接引用定义行（`[r]: /etc/passwd`） | 同上 |
| E2 | 所有网址方案都生成可点击的链接 | `TestExportE2HTMLIsDroppedAndOnlySafeLinksClick` |
| E2 | 保留原始 HTML 标签 | 同上 |
| E2 | 保留 `script`、`style` 的内容 | 同上 |
| E3 | 不拒绝超过 256 KiB 的输入 | `TestExportE3InputOver256KiBIsRefused` |
| E3 | 页数上限不在 `showPage` 里检查 | `TestExportE3PageCapStopsInsideShowPage` |
| E3 | 表格行数不设上限 / 列数不设上限 | `TestExportE3HugeTablesAreCapped` |
| E3 | 列表深度不设上限 / 引用深度不设上限（递归溢出） | `TestExportE3NestingIsCapped` |
| E3 | 导出的运行没有时限 | `TestExportRunIsOneFixedArgvWithoutNetwork` |
| E3 | （D33 取代：不再有已知的灾难性输入）会回溯的行内正则由时限结束 | `TestExportE3CatastrophicInlinePatternEndsByTheClockAndLeavesNoFile`（容器里 `timeout -s KILL 4`：退出码 137、没有文件；时限本身是容器的，所以没有"去掉"这一行，去掉时限那一行见上） |
| E4 | 双向与格式字符不去掉 / 路径部分不去掉 / 原扩展名不去掉 / 长度不截 | `TestExportName` |
| E5 | 模型的文字进了命令行 | `TestExportRunIsOneFixedArgvWithoutNetwork`（命令行必须等于常量、不含任何模型文字） |
| E5 | 导出模式接受 `--title`、`--landscape` | `TestExportTakesTheTitleFromFrontMatterAndRefusesFlags` |
| E6 | 导出的运行带出口 | `TestExportRunIsOneFixedArgvWithoutNetwork`（`RunSpec.Egress` 必须为假） |
| 容量 | 不限流 | `TestExportDoesNotUseTheMembersQuotaAndIsRateLimited` |
| 容量 | 导出占成员的名额（用 `Create`） | 同上（成员占满 8 个仍要能导出） |
| 容量 | 没有导出池 / 池用完不归还 | `TestExportPoolFullIsCapacity` |
| 交付 | 不验票据 / 拒绝时没有 `no_delivery` | `TestExportWithoutATicketIsTheSameRefusalAsExportFile` |
| 交付 | 不删工作区 | `TestExportDeliversThePDFAndDeletesTheWorkspace` |
| 交付 | 跳过 `files.Check` | `TestExportErrorCodes`（输出不是 PDF） |
| 格式 | （D32 取代）`md` 不开容器 | 该测试已改为 `TestExportMarkdownRunsTheSameSanitiser`，见下表 |
| 上线 | 开关关着也提供工具 | `TestExportOffMeansTheCatalogIsUnchanged`（与此前的目录逐字节比较） |
| 错误码 | 超时报成 `render_failed` | `TestExportErrorCodes` |

`picture()` 里的"导出模式不读图片"是第二道保险：只去掉它，E1 的测试仍通过（外面一层已经不会走到那里），所以没有单独的一行。

**验证。**`make test`；md2pdf 的渲染测试需要 Docker 和 office 镜像（`IDP_SANDBOX_OFFICE_IMAGE`，默认 `idp-sandbox-office:dev`），容器一律 `--rm`、无网络、带标签 `idp-sandbox-dx-test=<随机串>`，只清理自己建的。

**反向验证（评审后的修订，D31–D38，2026-12-03）。**先写测试，当时都红（Go 的是编译失败或断言失败，md2pdf 的是行为失败：`--export-md` 是用法错误、20 多种 256 KiB 的输入在 3 秒的限时里没有结束、标题带着 U+202E）；写完后全过。每项去掉后，下列测试失败，恢复后全过：

| 项 | 去掉 | 失败的测试 |
|---|---|---|
| D31 | `busy` / `capacity` / `rate_limited` 不带 `errorCode` | `TestRefusalsCarryAnErrorCode`（`sandbox_create` 到上限、`sandbox_run` 对忙的工作区与没有空位、`sandbox_delete` 对忙的工作区）、`TestFailureMapsErrorsToCodes` |
| D32 | `name` 不声明 `idp-member-text` | `TestExportSchemaAndAnnotations` |
| D32 | `md` 用 PDF 的命令行 | `TestExportMarkdownRunsTheSameSanitiser` |
| D32 | 图片不换占位 / 所有方案的链接都留下 / 原始 HTML 留下 | `TestExportMarkdownIsSanitisedLikeThePDF` |
| D32 | 占位不转义 / 其他方案的自动链接留下 / 只是文字的定义仍是定义 / 剩下的 `](` 不转义 | `TestExportMarkdownLeftoversAreHarmless` |
| D32、D33 | 长行不整体无害化（`[a](`×60000 在一行里） | `TestExportAdversarialInputsAreLinear` |
| D33 | 注释、`script`/`style` 块、标题末尾的 `#` 改回正则 / 行内文字不分块 | `TestExportAdversarialInputsAreLinear` |
| D33 | 段落不分段排版 | `TestExportAdversarialInputsRenderInTime` |
| D34 | 标题回退到第一个标题 / 不去掉控制、双向与格式字符 | `TestExportTitleOnlyFromFrontMatterAndCleaned` |
| D35 | 先记限流再占名额 | `TestExportFullPoolDoesNotChargeTheRate`（六次被容量拒绝之后，成员仍有六次） |
| D36 | 任何 `[x]:` 行都当定义丢掉 / 链接文字里的地址也成链接 | `TestExportReferencesAndNestedLinks` |
| D37 | 只去固定名单的字符 | `TestExportName`、`TestExportNameStripsEveryFormatCharacter`（遍历整个 Cf 类） |

两道保险只去掉其中一道时测试仍通过（外面一层已经挡住）：行内"一块里 `*`、`_`、`~` 超过 40 个就不套样式"（分块已经把代价限住）、"超过 100 个字符没有空格的词可以在任意处断开"（分段排版已经限住）。

**反向验证（D39、D40，2026-12-08）。**测试先写，当时都红（输入接受 `format: md` 与 `format: pdf`、目录里有 `md` 选项、`md2pdf --export-md` 退出码 0、`owner_quota` 与 `render_timeout` 还是旧代码）；写完后全过。每项去掉后下列测试失败：

| 项 | 去掉 | 失败的测试 |
|---|---|---|
| D39 | 输入又接受 `format` / 目录又提供 `format` | `TestExportHasNoMarkdownFormat`、`TestExportSchemaAndAnnotations` |
| D39 | `md2pdf` 又接受 `--export-md` | `TestExportHasNoMarkdownMode` |
| D40 | `ErrOwnerQuota` 又映射为 `capacity` | `TestFailureMapsErrorsToCodes`、`TestOwnerQuotaAndRenderTimeoutHaveTheirOwnCodes` |
| D40 | 渲染超时又叫 `timeout` | `TestExportErrorCodes`、`TestOwnerQuotaAndRenderTimeoutHaveTheirOwnCodes` |

上面 D32、D33 的 `md` 行与对应的测试（`TestExportMarkdownRunsTheSameSanitiser`、`TestExportMarkdownIsSanitisedLikeThePDF`、`TestExportMarkdownLeftoversAreHarmless`）随 `--export-md` 一起删除，不再适用；D33 的线性扫描、分块与排版上限只留 PDF 的部分（`TestExportAdversarialInputsAreLinear` 现在只测 `--dump --export`）。

## 交付的文件名与 HOST 检查的名字一致（D41；决策人委托维护方决定；HOST 的 D236–D239 配套）

HOST 在交付前按终名检查文件名。沙箱必须交付的就是被检查的名字，否则成员看到的不是被检查的。

- `files.SafeName` 与 Workspace 的对齐：去掉所有格式字符（Cf）。
- `files.NameFilterChanges(name)`：字符过滤会从名字（最后一段路径）里拿走字符时为真。
- `sandbox_export_file`：给定的名字，或名字清理后为空时从 `path` 派生的名字，只要过滤会改变它，就拒绝交付（`IsError`，detail `name=refused`），而不是交付一个改过的名字。

测试（先红）：`TestSafeNameTakesFormatCharactersOutLikeTheWorkspace`、`TestAnExportNameTheFilterWouldChangeIsRefused`（5 种情形原先都被交付）。

| 防御 | 移除 | 变红的测试 |
|---|---|---|
| SafeName 去 Cf | 去掉 | TestSafeNameTakesFormatCharactersOutLikeTheWorkspace、TestAnExportNameTheFilterWouldChangeIsRefused |
| 过滤会改变则拒绝 | 不拒绝 | TestAnExportNameTheFilterWouldChangeIsRefused |
| 派生名同样检查 | 不检查 | 同上 |

## 交付的名字：只接受不被清理改变的名字（D42；决策人委托维护方决定；idp-host D253、D257 配套，修订 D41）

HOST 现在算出最终交付的名字并总是显式传 `name`。沙箱只在自己的清理对它**什么也不改**时才接受，否则拒绝，这样被检查的名字与被交付的名字逐字节相同。

- `files.NameUnchanged(name)`：`name != "" && SafeName(name) == name`。丢字符（含 U+FFFD 以外的所有不可保留字符）、目录部分、首尾空白、前导点、200 字节截断都算改变。`NameFilterChanges` 取消。没有给 `name` 时，由 `path` 的最后一段派生，同样要求不变。
- `document_export`：仅当 `ExportName(name, ".pdf") == name`（不丢字符、扩展名已是 `.pdf`、不需截断，120 字节）才接受。拒绝的信息不带名字。原来的 `"name":"n"` 之类的测试改为 `"n.pdf"`。
- 不显示的字符：`notShown` = Unicode `Cf ∪ Other_Default_Ignorable_Code_Point ∪ Variation_Selector`（变体选择符、U+034F、Hangul 填充符、蒙古文自由变体选择符、高棉固有元音也在内），`SafeName` 与 `ExportName` 同用；idp-workspace 的 `SafeName` 同改。

测试：`TestEveryCharacterThatIsNotShownIsTakenOutOfAName`、`TestNameUnchangedIsTrueOnlyForANameTheCleaningLeavesAlone`、`TestAnExportNameTheFilterWouldChangeIsRefused`（加了变体选择符、目录部分、尾部空格、前导点、201 字节）、`TestADocumentExportNameThatExportNameWouldChangeIsRefused`。

| 防御 | 移除 | 变红的测试 |
|---|---|---|
| 不显示字符是属性 | 回到只有 Cf | TestEveryCharacterThatIsNotShownIsTakenOutOfAName |
| `sandbox_export_file` 只接受不变的名字 | 不检查 | TestAnExportNameTheFilterWouldChangeIsRefused |
| `document_export` 只接受 `ExportName` 的结果 | 不检查 | TestADocumentExportNameThatExportNameWouldChangeIsRefused |

## 名字属性带标记（D43；决策人委托维护方决定；idp-host D265 配套）

HOST 只把最终名字写进 schema 里带标记的属性，不再靠属性名猜：`sandbox_export_file` 的 `name` 声明 `format: "idp-file-name"`，`document_export` 的 `name` 声明 `format: "idp-pdf-name"`（原来是 `idp-member-text`；`markdown` 仍是，所以 HOST 对这个工具的成员文字检查不变）。目录因此变了，网关会报漂移（D51）：**HOST（idp-host ac5d9fd 起）与沙箱（e67781d）在同一个窗口里一起上线，然后对沙箱的各个 target 重新发现目录并批准；批准之前网关的 `driftAction` 挡住沙箱的工具，文件交付被拒绝。HOST 没有按工具名的回退：网关给的名字是 `target__tool`，裸名永远匹配不上（idp-host D267）。** `testdata/catalog_office_files.json` 是有意改的。

| 防御 | 移除 | 变红的测试 |
|---|---|---|
| `document_export` 的名字标记 | 去掉 | TestExportSchemaAndAnnotations、TestExportOffMeansTheCatalogIsUnchanged |
| `sandbox_export_file` 的名字标记 | 去掉 | TestFilesComeInAndGoOutByteForByte、TestExportOffMeansTheCatalogIsUnchanged |

## 第 2 批：交付的文件先暂存、检查，再提交（D44–D50；决策人委托维护方决定；依据 `docs/adr/delivered-files-design-v2.md`，idp-host D268–D278 配套）

**D44 两段交付。** `IDP_SANDBOX_STAGED_DELIVERY=1`（默认关；`IDP_SANDBOX_OWNER=ingest` 时拒绝启动）。开着时 `sandbox_export_file` 与 `document_export` 只暂存：字节先在 Go 里做结构检查（`files.CheckDelivery`），再在新的抽取器容器里检查，通过才存进服务的内存（保管区，从不挂载）；答复在 `structuredContent.stagedDelivery`。交付只在 `sandbox_delivery_commit` 里发生，它是唯一拿写票据的工具，交付的是保管的字节，不是工作区里的文件。`sandbox_delivery_discard` 幂等。关着时目录与行为逐字节不变（`TestStagedDeliveryOffKeepsTheCatalogueAsItWas`），导入用的 `files.Check` 不变（`TestImportIsNotHeldToTheDeliveryRules`）。

**D45 暂存仓与状态机**（`internal/sandbox/stage.go`）：暂存号 128 位随机；绑定所有者（tenant/subject）与 client、名字、摘要；提交时重算摘要；名字或摘要不同则作废（`stage_mismatch`）；票据不是同一所有者的写票据则 `no_delivery` 且暂存留下；提交中再来一次 `busy`；成功后留墓碑到 TTL，重复提交返回同一结果不再 Put；Workspace 拒绝作废并带原来的 code，没回答作废并报 `delivery_unknown`、不重试。TTL 5 分钟；每成员 2 个、全局 8 个；已满时只挤超过 60 秒（HOST 检查预算）的暂存，最老的先挤（成员自己的上限只挤同一 client 的；全局上限我选了可挤任何超过 60 秒的暂存，v2 没说清）；每成员同时 1 个检查，全局 2 个，排队 4 个最多等 5 秒；导出每成员每分钟 6 次（`document_export` 由渲染记一次，不重复记）。沙箱自己拒的暂存当场丢掉，答复里的暂存号无法提交。`ReapStages` 每 30 秒清到期的暂存与墓碑，并让后端删掉超过两倍超时（40 秒）的抽取器残留。**单实例**按决定 3 做成静态检查：服务不读自己的 Deployment；`tests/deploy` 与平台 `tools/k8s_check.py` 查 `replicas: 1`、`Recreate`，RUNBOOK 写明。

**D46 抽取器隔离**（镜像 `idp-sandbox-filecheck`，`deploy/filecheck/`）。Docker：每次新容器；新的有标签的卷写入输入后以只读挂到 `/in`，没有 `/work`；无网络、只读根、去掉全部能力、`no-new-privileges`、用户 65534、`IpcMode private`、512 MiB 不带交换、1 CPU、16 个进程、`nofile` 64、`fsize` 0、`/tmp` 8 MiB `noexec`、`LogConfig: none`、20 秒；输出从附着流读；配了 `IDP_SANDBOX_RUNTIME` 就用 gVisor。Kubernetes：Job，`IDP_SANDBOX_CHECK_RUNTIME_CLASS`（默认同运行）；角色标签 `check`（NetworkPolicy 与测试已加入）；输入是分块 ConfigMap，只读挂 `/in`，由抽取器自己拼起来并算摘要；wrapper 先设 `ulimit -c 0 -n 64 -f 0`（失败就退出），stderr 走管道读进内存，不写 `/tmp/idp-stderr`；读完输出，Job、Pod 与 ConfigMap 马上删；ConfigMap 配额 48 升到 128。抽取器的输出严格解析（未知字段、不合法 UTF-8、多个值、不在表里的判定、`ok` 以外带文字都是 `check_failed`），回显的输入摘要必须等于保管的摘要（`input_hash`）；超过 7 MiB 是 `too_large`；超时、内存不够（含 Python 的退出码 3）、崩溃分别是 `check_timeout`、`check_oom`、`check_failed`，永远不是 ok。`detail` 只能是封闭词表里的词（`files.GoDetails` ∪ `internal/filecheck/details_py.txt`），其他一律 `other`。

**D47 B1（默认拒绝，两道取并）。** Go（`internal/files/deliver.go`）：类型白名单与按内容嗅探、CFB 头（加密的 OOXML）、zip 布局（首个头在 0、EOCD 在末尾无注释、条目首尾相接无空隙与重叠、本地名等于中央名、不分大小写的重名、加密位、只用 store 与 deflate、符号链接、`..`、绝对路径、反斜杠、zip64）、实际读出的字节（部件 64 MiB、合计 256 MiB、比例 200、条目 10000、CRC）、XML（DOCTYPE/ENTITY、处理指令、编码、深度 256；VML 只做文字扫描）、内容类型与主部件类型（宏、模板、放映、xlsb）、宏部件、OLE/ActiveX/内嵌（只放行图表的内嵌 xlsx，递归查一次）、加载项与数据源、关系（外部只放 http、https、mailto 的超链接；绝对 URI/UNC 即使没标外部也拒）、非 XML 部件的字节嗅探（只收 PNG、JPEG、printerSettings ≤ 64 KiB、内嵌字体）、PDF（头、`%%EOF` 之后只有换行、一个修订、`/Encrypt`、按 Annex F 四条判线性化）、文本（UTF-8，UTF-16、NUL、C0/C1 拒）、PNG 与 JPEG（结构、像素 ≤ 4000 万、APNG 拒、**在算摘要之前去掉元数据**，再处理一次得同样的字节）。Python（`deploy/filecheck/filecheck`）：zip 限额、expat、O1 的定义名、O2 的元素、SVG 白名单与 PNG 回退、O6 具名 URL 属性、DOCX 域白名单、XLSX 函数白名单与外部引用、PPTX 超链接、PDF（strict、警告即拒、动作白名单、签名、XFA、限额）、CSV、Markdown。

**D48 B2 `full` 形式。** 见设计 §4：只取文字类值与带文字的属性，解码 `_xHHHH_`、实体、`w:sym`；U+001E 硬边界；4 MiB 上限；整个 `stagedDelivery` 按 `json.Marshal`（转义 `<>&` 与控制字符）≤ 6 MiB，超了 `too_large`、不保存（`TestEncodedFormsAreBounded`）。

**D49 接口（与 idp-host 1.18.0 的严格解析逐项核对过；与我最初的选择不同的地方是 `detail` 与 `mediaType` 为空时省略）。**
`stagedDelivery = {stage, sha256, name, size, mediaType, verdict, detail?, forms?: {full}, checked?}`：`stage` 总是 32 位十六进制（被拒的也有，但不可提交）；`detail` 只在拒绝时出现；`forms` 与 `checked` 只在 `ok` 时出现，图片没有 `forms`；`mediaType` 是扩展名的类型。被拒的内容是**非错误**的结果，文字 `the file was not accepted: <verdict>`；暂存成功的文字 `staged N bytes for checking`。暂存工具的 `target` 必须是字面量 `output`；像票据的值（两个点或超过 64 字符）回 `needs_staged_host`，其他回 `invalid_input`。提交工具的属性正好是 `stage`（`format: idp-delivery-commit`，32 位十六进制）、`sha256`（64 位十六进制）、`name`（不加格式标记，免得 HOST 当成名字属性）、`target`（`idp-delivery`），`additionalProperties: false`；成功回 `deliveredFile`，失败是带 `errorCode` 的 `isError`：`stage_gone`、`stage_mismatch`、`no_delivery`、`busy`、`capacity`、`rate_limited`、`too_large`、`delivery_unknown`（其余 `invalid_input`、`delivery_failed`，HOST 当 `commit_failed`）。丢弃工具只有 `stage`（`idp-delivery-discard`），永远成功。**语料库的 `full` 形式**写在 `tests/corpus/forms/corpus_forms.json`，形状 `{"forms":[{"name","full"}]}`，交给 HOST 的误拒测试用。

**D50 误拒语料库。** `tests/corpus/gen.py` 在测试时用文字骨架打包（仓库里没有二进制文件；officecli 与 md2pdf 的真文件另有可选测试，办公镜像在才跑）。66 个文件：docx 12、xlsx 11、pptx 7、pdf 9、md 6、txt 5、csv 6、png 5、jpg 5；含目录、`people.xml`、`creationId`、`&` 公式、HYPERLINK、`&A &F &K`、DATE 域、matplotlib 式 PDF（手工骨架，主机上没有 matplotlib/python-docx/openpyxl/python-pptx）、有 PNG 回退的 SVG、敏感度标签、WPS 部件、数字表 PDF、旧式 VML 批注。全部 B1 `ok`，`full` 都产出，按段套 HOST 的近似检查（邮箱、手机、Luhn 卡号、`\d{17}[\dXx]`）**误拒 0**；把各段用空格连起来则 `docx_card_like_table` 与 `pdf_number_table` 误中，说明硬边界不可少。

### 测试：先写、先红
- Go 结构检查：`internal/files/deliver_test.go` 先对放行一切的桩跑，97 个失败项（`red-files.txt`），再实现到全绿。暂存仓：对返回 `ErrInvalid` 的桩 17 个测试红；工具层：6 个红加一个 panic；Docker 后端：3 个红；Kubernetes 后端：4 个红。（`TestStagedDeliveryOffKeepsTheCatalogueAsItWas` 与驱动测试 `driver_test.go` 一开始就绿：前者钉住没改的行为，后者在驱动之后写；它们的价值由下面的移除行证明。）
- Python 侧（`internal/filecheck`）：对"总是 ok、`full` 为空"的桩 31 个顶层测试红，实现后全绿。

### 移除行（每行：拿掉控制，测试变红，再恢复）
| 控制 | 变红的测试 |
|---|---|
| 提交绑定摘要与名字 | `TestACommitWithAnotherHashOrNameIsRefusedAndVoids`、`TestADoubleCommitDeliversOnce` |
| 提交时重算摘要 | `TestTheCommittedBytesAreTheStagedBytes` |
| 所有者与 client 绑定 | `TestAStageOfAnotherOwnerOrClientIsGone` |
| 墓碑 | `TestADoubleCommitDeliversOnce`、`TestACommitAfterDiscardOrEvictionIsGone` |
| 只挤超过 60 秒的 | `TestAStageYoungerThanTheCheckBudgetIsNeverEvicted` |
| 每成员暂存上限 | `TestStageLimitsAndTtl`、`TestAStageYoungerThanTheCheckBudgetIsNeverEvicted` |
| TTL | `TestTheGlobalStageLimitAndTheTtl` |
| 每成员 1 个检查 | `TestChecksAreBoundedPerMemberAndInAll`（挂起） |
| 短队列 | 同上（要求"立即拒绝"而不是等到超时） |
| 每分钟 6 次 | `TestExportsAreRatedPerMember` |
| 提交中再提交 = busy | `TestACommitDuringACommitIsBusyAndAWorkspaceFailureVoids` |
| 提交里查所有者的写票据 | `TestACommitWithoutTheOwnersWriteTicketKeepsTheStage` |
| Workspace 失败作废 | 同 busy 行 |
| 沙箱先做 Go 结构检查 | `TestAStageTheCheckRefusesIsDroppedAtOnce` |
| ingest 实例不开 | `TestStagedDeliveryIsOffByDefaultAndNeverOnTheIngestInstance` |
| 抽取器残留的周期清理 | `TestReapRemovesLeftoverCheckContainers`（sandbox、engine、kube 各一） |
| 输入摘要回显 | `TestAMismatchedInputHashIsRefused` |
| 严格解析抽取器输出；4 MiB 上限 | `TestTheExtractorsOutputIsReadStrictly` |
| Go 与 Py 取并（忽略 Go 的拒绝） | `TestAnExtractorThatSaysOkCannotOverrideTheStructuralCheck` |
| `detail` 封闭词表 | `TestRefusalDetailIsFromTheClosedList` |
| 票据形状的 `target` 拒绝 | `TestAStageToolRefusesATicketAsTarget`（两个工具） |
| 编码后 ≤ 6 MiB | `TestEncodedFormsAreBounded`（tools） |
| 开关关着时目录不变 | `TestStagedDeliveryOffKeepsTheCatalogueAsItWas`（以及全部既有目录测试） |
| `stage_gone` 码 | `TestCommitCodes`、`TestAStageOfAnotherMemberIsGone` 等 |
| 日志 `none`、只读输入、无 /work | `TestCheckContainersKeepNoLog`、`TestTheExtractorHasNoNetworkNoHoldAndAReadOnlyInputForReal`（真 Docker） |
| Z2 每一条（首尾相接、本地名、重名、加密位、方法、符号链接、`..`、绝对、反斜杠） | `TestZipAnomaliesAreRefused` 的对应子测试 |
| Z3 CRC、比例、部件与合计上限、条目数 | `TestZipBombsAreRefusedWithinTheLimits`、`TestZipAnomaliesAreRefused/a_wrong_CRC` |
| Z5 DOCTYPE、处理指令、编码、深度 | `TestXmlHazardsAreRefusedByTheStructuralCheck` |
| CFB 头、主部件类型、宏部件各条、内嵌、关系类型、外部关系各条、媒体嗅探、未知部件、printerSettings、mailMerge、DataMashup、webextensions、queryTables | `TestEncryptedFilesAreRefused`、`TestRenamedAndMacroEnabledPackagesAreRefused`、`TestPartsAndRelationshipsThatCallOutAreRefused`、`TestOoxmlMediaIsSniffed` |
| T2 C0/C1、UTF-8 | `TestUtf16TextIsRefused` |
| PNG：CRC、APNG、像素、元数据去掉；JPEG：元数据去掉、EOI 之后、像素 | `TestPngMetadataIsStrippedAndAnythingOddIsRefused`、`TestJpegMetadataIsStrippedAndAnythingOddIsRefused`、`TestPolyglotsAreRefused` |
| PDF：`%%EOF` 之后、`/Encrypt`、一个修订、线性化的 /L、两段与两个 EOF、不相交 | `TestPolyglotsAreRefused`、`TestEncryptedFilesAreRefused`、`TestAnIncrementalUpdateIsRefusedAndARealLinearizedFileIsNot` |
| Python 侧各条 | 见 `internal/filecheck` 的移除行报告（约 50 项，每项一个测试变红；函数拒绝名单、`/Encrypt` 原始扫描各有另一层，单独拿掉仍绿，两层都拿掉才红） |

两层互相覆盖，单独拿掉一条仍绿的 Go 规则（"两道保险"）：EOCD 注释（目录位置检查也拒）、最后一个条目与目录之间的字节（`zip.gap`）、zip 声明的大小（CRC 与上限也拒）、vbaProject 与宏内容类型（未知部件拒）、EMF（未知部件拒）、UTF-16 BOM 与 NUL（UTF-8 检查拒）、IEND 之后的数据（块布局拒）、线性化的 `/Prev` 与最后的 startxref（链式走 xref 时拒）。

### 剩余风险的钉子（R1–R7，`internal/filecheck`，断言"照常交付"）
`TestResidualAWordCompletedByHidingItsMiddleIsDelivered`、`TestResidualDisplayBuiltTextIsDelivered`、`TestResidualLayoutBuiltTextIsDelivered`、`TestResidualGlyphAndAppearanceTextIsDelivered`、`TestResidualBidiInContentIsDelivered`、`TestResidualAlternateReadingsAndLookalikesAreDelivered`、`TestResidualNumericCellsAreNotRedacted`。行为一变钉子就红，同时要改下表。

| 剩余风险 | 为什么留 |
|---|---|
| 有意隐藏（颜色、字号、透明、裁剪、隐藏属性、把词的中间藏起来） | B2 只防无意泄漏 |
| 显示时拼字（公式、数字格式、域 QUOTE/SYMBOL/IF、大写属性） | 同上 |
| 版面拼字（PDF Td 乱序、PPTX 并排的形状；PDF 行内大间隙当列，实现是按两个以上空格切布局文字，是"大于一个字号"的近似） | 没有排版引擎 |
| 字形与看不见的绘制（ToUnicode、Type3、内嵌字体、外观流） | 要渲染 |
| 内容里的双向控制、形近字、UTF-16 读法、base64 | 同有意隐藏 |
| 没取的数据：数字类型的值、id、坐标、docVars、域指令、PDF 二进制串 | 防误拒 |
| 图里的字、EXIF 方向丢失 | 要文字识别；不改像素 |
| 提交后 HOST 在记录前崩溃 | 不做两阶段提交；Workspace 的 D41 记录可对账 |
| Kubernetes：ConfigMap 进 etcd 的历史；节点上短暂存在的 Pod 日志 | 平台机制：读完即删、命名空间不进日志采集、etcd 压缩与加密 |
| 升级之前交付的文件没检查过 | 不追溯 |

### 没测的
Kubernetes 上真实的 ConfigMap 分块挂载、gVisor RuntimeClass 与 `ulimit` 在节点上的表现（只在假 API 与真 shell 上测过，kind 由平台的完整运行覆盖）；`LogConfig: none` 只在本机 Docker 上用 `docker logs` 验证；2000 页的 PDF 在 20 秒内是否够没有实测；PDF 256 MiB 合计解压预算没有测试；图表内嵌 xlsx 在 Python 侧的递归没有专门的测试（Go 侧有）；matplotlib、python-docx、openpyxl、python-pptx 这台机器上没有，语料库用骨架代替。

### v2 里不对或没说清的地方
1. 线性化文件的第一段 xref 会让 pypdf strict 报 "Xref table not zero-indexed"；放行这一条警告，且只在 Annex F 四条都成立之后。
2. XMP 包是处理指令（`<?xpacket?>`），解析前先去掉，否则"处理指令拒绝"会误拒带 XMP 的 PDF。
3. 真实的 Excel/openpyxl VML 往往不是良构 XML：VML 只做文字扫描，不严格解析。
4. pypdf strict 不检查页树 `/Count`；抽取器自己数。
5. "PDF 行内间隙大于一个字号"没法不渲染就量，用按空格切分近似。
6. v2 §2.2 说被拒的是 `stage` 总有 32 位十六进制：HOST 的解析器只要求 `ok` 时有；我始终给，但它不可提交。
7. 全局暂存上限已满时能挤谁，v2 只写了同一所有者；这里选了任何超过 60 秒的暂存。
8. K17 的运行时检查按决定 3 改成静态检查；`tools/k8s_check.py` 里是否查沙箱的副本数是平台的事。

## 第 2 批审查之后的修正（D51–D58；决策人委托维护方决定；依据 `delivered-files-design-v2.md` 附二、附三）

两轮代码审查确认了协议核心与 Docker 隔离；下面是必须改的：两个 B1 绕过、几类正常文件的误拒、一处服务 OOM、Python 一侧在 CI 里从未真的跑过。每一条先写测试、看它红、再改；红的证据是"对旧代码跑新测试"和"拿掉控制再跑"。

**D51 按内容类型分派，不按路径（附三.1）。** Python：先读 `[Content_Types].xml`，经 `_rels/.rels` 找主部件；**每个** XML 部件（按类型或开头的字节判断）都过域扫描、结构检查与公式检查，不论放在哪个路径；SVG 按类型或根元素认；名字从每个工作簿类型的部件里读。Go：XML 部件必须有 XML 类型；PNG、JPEG 的类型要对得上字节；`.bin` 只在类型含 printerSettings 且字节不是任何文件格式也不是 XML 时放行（≤ 64 KiB）；`.ttf/.otf/.ttc` 字体按字节放行。审查的三个 PoC（主部件在 `docProps/document.xml` 的 DDEAUTO、`xl/printerSettings/sheet1.bin` 里的 `_xlfn.WEBSERVICE`、名为 `image2.xml` 的 SVG 里的 `<script>`）现在都被拒。测试：`TestPartsAreDispatchedByContentTypeNotByPath`、`internal/filecheck/fixround_test.go`。

**D52 域：** 外层指令以嵌套域开头就拒（`docx.field.other`；`{ {QUOTE "DDEAUTO …"} }`）。

**D53 PDF。** `/Prev` 不再按整个文件匹配（大纲里的 `/Prev` 曾让 pypdf 6.21.4 的两个书签文件被拒），只看 `chain[0].hasPrv`、段数与 `%%EOF` 数；语料里有两个书签的 pypdf 文件与三个书签的 reportlab 文件。单个流的上限设在 pypdf 实际读的 `Configuration` 里（旧代码设的是已弃用的常量，40 MiB 流的测试现在会红）。PDF 的对象数把对象流里的对象算上；xref 的 `/Index`、`/Size` 有上限。

**D54 内存（OOM）。** 结构检查逐个条目流式：XML 直接在解压流上扫（UTF-16 才读进内存），只保留关系、内容类型、`/embeddings/` 下的 xlsx 与 VML，合计 ≤ 48 MiB；`CheckDelivery` 放在每成员的位子与检查池的位子**之后**。实测：4.5 MiB 的 docx、解开 40 MiB 的 XML，堆比基线多 112 MiB（旧）→ 1 MiB（新）（`TestAnOoxmlPackageIsCheckedAsAStream`，GOGC=10 下取峰值）。Deployment 的内存限额 256 Mi → 768 Mi（请求 384 Mi），`tests/deploy` 按 RUNBOOK §8 的算式检查。

**D55 CI 真的跑 Python 与隔离测试。** `deploy/filecheck/fetch-wheel.sh` 按 SHA-256 取 pypdf 轮子；`make filecheck-image`、`make corpusgen-image`、`make test-ci`（`CI=true`）；`ci.yml` 先建两个镜像再测试；`CI=true` 时 python、pypdf、Docker、镜像缺哪个，测试都是失败（`ciSkip`、`skipOrFail`），不是跳过。一次 `CI=true` 的完整 `go test -race -v ./internal/... ./tests/deploy/`：812 个测试，PASS 812，SKIP 0；集成测试（真 Docker、重建后的镜像）全过。`build.sh` 在 `umask 077` 下也能跑（临时目录与文件显式 chmod，让 65534 读得到）。

**D56 不该拒的正常文件（附三.7）。** 工作簿与文档内的超链接（`#Sheet2!A1`，Go 与 Python 两侧）；内嵌 `.ttf/.otf`；Markdown 先去掉围栏代码与行内代码再做 HTML 检查（代码文字仍在 `full`；缩进式代码块没有处理）；CSV 以 `+`/`-` 开头、后面只是数字类内容的格放行（`+86 138 0013 8000`、`-$5.00`），`=`、`@`、`+`/`-` 后跟非数字（`- done`）、制表符或回车后跟 `=+-@` 照拒；txt、csv、md 只要合法 UTF-8 且没有被禁的控制字符（允许 `\f`），不按魔数嗅探（以 MZ、GIF8 开头的文字是文字）；独立图片末尾只有 0 字节填充时放行并去掉；处理指令放行 `mso-application`、`mso-contentType`；大表格流式处理（110k×10 约 3 秒），`full` 超过 4 MiB 是 `too_large`（"把文件拆小"），这是写明的已知限制；函数清单按官方清单补全（`ISOMITTED`、`MUNIT`、`USDOLLAR`、`ECMA.CEILING` 等，`testdata/xlsx_standard_list.txt` 496 个名字）；`ppaction://` 只放 `noaction`、`hlinkshowjump`、`hlinksldjump`，`hlinkpres`、`hlinkfile`、`ole`、`macro`、`program` 拒。

**D57 `full` 补上与 B1 补漏（附三.8、9；附二.2）。** 补：图表系列名字面量、`tblCaption`/`tblDescription`、新式批注作者、透视表字段名与项目名；图片元数据的解压预算按每个文件；应用自己生成的编号（KSOProductBuildVer、ICV、KSOTemplateDocerSaveRecord、ContentTypeId、MSIP 标签的 SiteId/ActionId/SetDate/ContentBits/Method）与非文字类型的自定义属性不进 `full`，`app.xml` 只取 Company 与 Manager。B1：`_xll.`、`_xludf.` 前缀的加载项函数不能用 `_xlpm.` 之类的前缀混过（调用、LAMBDA 参数、定义名三处）；透视的 `cacheField`/`calculatedItem` 的 `formula` 属性当公式查；Markdown 的 `<input>` 拒，alt 文字里有方括号的远程图片照样认出。语料库自己的电话近似规则已删（附二.3），只断言 B1 通过与 `full` 产出。

**D58 时序、结果与小问题。**
- 暂存保护时间 60 → 90 秒（附二.9）；整个暂存调用有 48 秒的总截止时间（`IDP_SANDBOX_STAGE_DEADLINE_S`，附二.7），超了答复判定 `check_timeout`（非错误的结果，HOST 当暂时性）；抽取器残留的回收界限 120 秒（一个 Job 活 20+30 秒，等它最多再 15 秒；`ValidateStaged` 检查它不得小于 timeout + 45 秒）；回收不删正在提交的暂存。
- Workspace 交付：4xx 以外（5xx、2xx 但正文不是文件记录、连接失败）都是 `delivery_unknown`，不能报成失败（`TestADeliveryThatMayHaveBeenTakenIsNotAFailure`）。
- `ParseOutput`：`checked:"image"` 当且仅当文件是 png、jpg；`text`、`partial` 必须带 `full`（附三.12、附二.8）；`sha256` 要么填好要么不出现；`detail`、`mediaType` 为空时省略。`tests/corpus/stage_results.json` 是真实的暂存结果（文字通过、图片通过、内容被拒、太大），`stage` 是固定的 32 个 0，给 HOST 的契约测试用。
- 每次检查一行日志 `msg=check`（`verdict`、`detail`、`checked`、`size`、`ms`，没有名字与文字）和计数 `idp_sandbox_calls_total{tool="check",outcome="<verdict>"}`，名字写在 RUNBOOK §8。
- `ValidateStaged` 在读完 `IDP_SANDBOX_TRANSFER_MB` 之后才调用；死代码删了；`docker_test` 的变量遮蔽修了；拆掉后不会单独变红的控制标成"纵深防御"，不算移除行。

**D59 语料库用真实工具生成（附三.13）。** 测试专用镜像 `deploy/corpusgen/`（python-docx、openpyxl、python-pptx、matplotlib、reportlab、pypdf，21 个轮子各按 SHA-256 固定，`--require-hashes`，仅构建时联网），测试时在无网络、只读根的容器里现场生成，仓库里没有二进制文件，黄金 forms 来自生成结果（连生成两次逐字节相同）。192 个文件：docx 21、xlsx 19、pptx 13、pdf 27、png 12、jpg 11、csv 6、md 6、txt 5；按生成者：骨架 66、matplotlib 14、python-docx 9、openpyxl 8、python-pptx 6、reportlab 6、Pillow 6、pypdf 5（其余为 officecli 与 md2pdf 的可选测试）。审查抽样里被拒的 6 种情形各有一份：工作簿内超链接、内嵌 ttf、Mac 缩略图的 NUL 填充、SharePoint 的 `<?mso-contentType?>`、110k×10 的表、两个书签的 PDF。误拒 0。

### 本轮的移除行
| 控制 | 变红的测试 |
|---|---|
| PDF：`/Prev` 只看 trailer | `TestAPdfWithOutlinesIsNotAnIncrementalUpdate` |
| 文字不按魔数嗅探；允许 `\f` | `TestOrdinaryFilesThatWereRefusedAreNot` |
| PNG、JPEG 末尾 0 填充；ttf 字节；`mso-contentType` | 同上 |
| XML 部件要 XML 类型；`.bin` 要 printerSettings 类型 | `TestPartsAreDispatchedByContentTypeNotByPath` |
| 流式（不保留部件） | `TestAnOoxmlPackageIsCheckedAsAStream` |
| 结构检查在位子之后 | `TestTheStructuralCheckRunsOnlyWithAPlace` |
| 正在提交的不回收 | `TestAStageBeingCommittedIsNotReaped` |
| 90 秒保护 | `TestAStageIsSafeFromEvictionForNinetySeconds` |
| 回收界限；校验 | `TestReapRemovesLeftoverCheckContainers`、`TestStagedDeliveryIsOffByDefaultAndNeverOnTheIngestInstance` |
| 48 秒总截止；截止即 `check_timeout` | `TestAStagingCallHasADeadlineOfItsOwn`（挂起）、`TestADeadlineOverTheCheckIsACheckTimeout` |
| 5xx、2xx 坏正文即 `delivery_unknown` | `TestADeliveryThatMayHaveBeenTakenIsNotAFailure` |
| image 当且仅当 png/jpg；text 必须带 full | `TestCheckedIsImageIfAndOnlyIfTheFileIsAPngOrAJpg` |
| 文档内超链接 | `TestAnInDocumentHyperlinkIsNotExternal` |
| Python 一侧的新控制（分派、嵌套域、`Configuration`、`#` 链接、PI、NUL 填充、文字控制、ppaction、函数清单、逐文件预算、图表/表格/作者/透视文字、透视公式、Markdown 代码与 `<input>`、CSV 规则、对象流计数、`/Index` 上限、属性过滤） | `internal/filecheck/fixround_test.go` 与既有的攻击测试 |
| 纵深防御（单独拿掉仍绿，两层一起拿掉才红）：XML 按类型或按字节判断、`_xll` 的三处 | 由对方一层覆盖，不算移除行 |

## 第 3 轮修正（D60–D65；决策人委托维护方决定；依据 `delivered-files-design-v2.md` 附四）

核实审查发现两个新的 B1 绕过、一处流式没有覆盖到的内存、CI 的缺口。每条先写测试、对旧代码看红，再改。

**D60 部件名与内容类型一一对应（附四.1）。** Go 与 Python 各存一份"扩展名 ↔ 内容类型"表（`internal/files/parttypes.go`、`deploy/filecheck/filecheck` 的 `PART_TYPES`、`TYPE_ONLY_EXT`），`TestPartTypesTablesAreTheSameInGoAndPython` 保证两份相同：`.rels` 只能在 `_rels/` 下且是 relationships 类型，relationships 类型不能出现在别处；`.vml` 与 VML 类型互相独占；`.odttf`、`.fntdata` 必须是各自的字体类型；png/jpeg 的类型要对。对不上就拒（`ooxml.content_type`）。Python 不再按名字或类型跳过任何部件，所有 XML 部件都过域、结构与公式检查。审查的 PoC（`word/header1.rels` 里的 DDEAUTO、`xl/worksheets/sheet1.rels` 里的 `_xlfn.WEBSERVICE`、`header1.xml` 标成 relationships 或 VML）都被拒。测试：`TestPartNamesAndContentTypesCorrespond`（Go）、`TestAPartWhoseNameAndTypeDisagreeIsRefused`（Python）。

**D61 Markdown 不再去掉代码再检查（撤销 D56 里的这一条，附四.2）。** 按 CommonMark，原始 HTML 优先于行内代码，HTML 块、列表项、信息串又各有规则，两边对代码范围的理解稍有不同就是解析差异。现在代码里的文字照样检查，`full` 里照样有代码文字。审查的 PoC（反引号属性的 `<img>`、`<div>` 里的围栏、被列表项结束的围栏、反引号信息串、用另一种围栏字符结束）全部被拒，`TestMarkdownCodeIsScannedLikeTheRest`。**已知的误拒**：带 `<script>` 等主动 HTML 的 `.md`（代码示例里的也一样）。拒绝文字对模型说：把代码交成 `.txt`，或用 `document_export` 出 PDF（`TestAMarkdownRefusalSaysToDeliverTheCodeAsTextOrAPdf`）。

**D62 UTF-16 的 XML 流式解码（附四.3）。** `scanXML` 以前把整个 UTF-16 部件读进内存再转成字符串，比例到最后才查；一个 120 KB 的 docx 带 60 MiB 的 UTF-16 部件，堆峰值比基线高 418 MiB（审查测得 492 MiB）。现在 `utf16Reader` 边读边解码（代理对跨读取边界也对，半个代理对是错误），比例在读的过程中查。同一份 PoC：堆多 1 MiB，拒绝为 `too_large`/`zip.ratio`；12 MiB 的合法 UTF-16 部件堆多 1 MiB；最大的语料文件（6.1 MB 的 110k×10 表）Go 结构检查堆多 1 MiB。`TestUtf16PartsAreStreamedAndTheirRatioIsCheckedWhileReading`。"比例在读的过程中查"单独拿掉时，读完后的检查仍拒绝（纵深防御，内存由流式解码保证）。

**D63 CI（附四.4）。** CI 构建 office 镜像（`make office-image`），依赖它的测试真的跑；所有普通的 `t.Skip` 改成 `skipOrFail`（`tests/integration`、`internal/office`；`CI=true` 时算失败；留下的 `t.Skip` 只有 `-short` 的 120,000 行测试、`sh` 不存在、以及由 `tests/kind`、`deploy/e2e.sh` 自己的脚本驱动的 `tests/kube`、`tests/e2e`）。filecheck、corpusgen、office 三个构建脚本的 `BASE` 默认值改成镜像仓库的 python 3.12-slim（摘要由平台 `releases/mirror-images.yaml` 固定）；`deploy/check-images.sh` 查所有 Dockerfile 的 `FROM`、`ARG` 默认值与脚本的 `BASE` 默认值，CI 与 `TestEveryBaseImageIsTheMirrorsAndTheCheckSeesAFloatingOne` 都跑它。一次 `CI=true` 的完整运行：850 个测试，SKIP 0。

**D64 超时的答复符合契约（附四.5）。** 总截止时间到了的答复：`name`、`size`（读到什么填什么，没读到是 0）、`mediaType` 填好，没有 `stage`，`sha256` 已知才填；`stage` 现在是 `omitempty`，check_timeout 的结果也不带 `stage`。`tests/corpus/stage_results.json` 加了 `check_timeout` 一例（共五例），`TestAStagingCallHasADeadlineOfItsOwn` 与 `TestTheStageResultsGolden` 钉住。

**D65 小问题（附四.6）。** 等 Job 从创建那一刻起计时（`TestTheWaitForAJobCountsFromItsCreation`）；旗标关着时 Workspace 5xx 的错误文字与原来逐字相同（只是这个错误同时是 `ErrNoAnswer`，`unknown` 类型）；ingest 的保护只看名字（`IDP_SANDBOX_OWNER=ingest`），写进 RUNBOOK §8。

### 本轮的移除行
| 控制 | 变红的测试 |
|---|---|
| 表：扩展名 → 类型；类型 → 唯一的扩展名；`.rels` 只在 `_rels/` | `TestPartNamesAndContentTypesCorrespond` |
| 超时答复不带 stage | `TestAStagingCallHasADeadlineOfItsOwn`、`TestTheStageResultsGolden` |
| Markdown 拒绝文字 | `TestAMarkdownRefusalSaysToDeliverTheCodeAsTextOrAPdf` |
| 等待从 Job 创建起算 | `TestTheWaitForAJobCountsFromItsCreation` |
| 5xx 是 `delivery_unknown` | `TestADeliveryThatMayHaveBeenTakenIsNotAFailure` |
| 流式 UTF-16 | 对旧代码跑新测试：418 MiB（红） |
| Python 一侧（表、`.rels` 位置、Markdown 代码不再去掉） | 见 `internal/filecheck/fixround_test.go`；Python 里"跳过"收窄后的那条是纵深防御，由表覆盖 |

## 第 3 轮之后的三处小修（D66–D68；决策人委托维护方决定）

**D66 `check-images` 查全。** 审查拿构造的文件试，旧脚本只拦住了 `FROM python:3.12-slim`。现在 `deploy/check-images.py`（`check-images.sh` 调它）：`FROM` 只放 `scratch`、前面用 `AS` 声明过的阶段名、`${ARG}` 和镜像仓库的名字，裸的 `python`、`alpine` 与没声明过的阶段名都拒；被 `FROM` 用到的 ARG 的默认值必须是镜像仓库的名字（裸名字也拒，ARG 名里有数字也认）；任何带 `:` 或 `/` 的 ARG 默认值同样；脚本里每个 `--build-arg 名=值`、每个 `${名:-值}`，只要名字被某个 `FROM` 用到或含 BASE、IMAGE、IMG，值就必须是镜像仓库的名字、本仓库自己的镜像（`idp-…`）或变量（数字与布尔的开关不算镜像）。`TestEveryBaseImageIsTheMirrorsAndTheCheckSeesAFloatingOne` 加了 10 种构造的情形，对旧脚本 9 种没被看见（红），对新脚本全部看见；仓库自己通过。

**D67 图片类型的别名。** 生产者写的 `image/x-png`（`.png`），`image/jpg`、`image/pjpeg`（`.jpg`、`.jpeg`）都认；表在 `internal/files/parttypes.go` 与 Python 的 `PART_TYPES` 两边同改，`TestPartTypesTablesAreTheSameInGoAndPython` 仍然成立。别的图片类型（如 `image/gif`）照拒。

**D68 内容类型的参数。** Go 和 Python 现在同样处理：去掉 `;` 之后的参数、去空白、转小写，再比较。带参数的 relationships 类型挂在 header 上，Go 也拒（`TestImageTypeAliasesAndContentTypeParameters`，Python 一侧 `TestImageTypeAliasesAndParametersInTheExtractor`，对旧代码都是红）。

## 第 4 批：文件名规则与不显示字符的共用测试向量（D69；决策人委托维护方决定；设计在平台仓库 `docs/adr/name-vectors-design.md`）

**D69 本仓库是向量的生产者。** `internal/files/testdata/names.json`（`version` 1，只含 ASCII，输入输出写成 UTF-8 字节的小写十六进制，键序固定、2 空格缩进、末尾换行）；`internal/files/names_vectors_test.go`：`TestNameVectors`（`-update` 重写文件，平时断言实现等于文件，N5）、`TestTheNotShownSetIsTheSharedOne`（N1）、`TestSafeNameFollowsTheSharedVectors`（N2）、`TestExportNameFollowsTheSharedVectors`（N3）。

**方法。** 三个仓库各自对 0 到 0x10FFFF 的全部码位（不含代理区 D800–DFFF，Go 字符串放不进去）穷举自己的"不显示"判定，与沙箱生成的 `names.json` 里的 25 个闭区间比；`safeName` 70 条、`exportName` 45 条向量逐条比。向量文件由沙箱 `go test ./internal/files -run TestNameVectors -update` 生成，平时该测试断言沙箱的实现等于文件；HOST 与 Workspace 各存一份逐字节相同的复制，平台的 `GOLDEN_PAIRS`（`tools/platform.py check`）逐字节比较。

**实际结果：没有不一致。** 三个实现的"不显示"判定本来就是同一个表达式（Unicode 的 Cf、Other_Default_Ignorable_Code_Point、Variation_Selector 三个属性之并），穷举结果相同；截断、修剪、`document`、`.` 与 `..` 的结果也相同。取并集的规则（设计 2.4）因此没有改任何一个码位，也没有改任何一条名字规则；改动前后的码位集合相同，没有普通名字因此被拒绝或改变（带 VS16 的 emoji、ZWJ 连接的 emoji 序列在 D253 起就已被去掉选择符与连接符，向量里用 `heart`、`family` 两条固定下来）。

**移除行：** 在 HOST 的 `isInvisible` 去掉 U+2066 → HOST 的 N1 变红（见 idp-host D296）；在 Workspace 的 SafeName 保留 `|` → Workspace 的 N2 变红；改 HOST 复制的一个字节 → `platform.py check` 报 golden file differ。
