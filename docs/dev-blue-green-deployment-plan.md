# US 服务器本地构建蓝绿部署方案

## 1. 权威约定

本文是 `dev` 分支在 US 服务器的唯一应用发布流程：**从已推送的精确提交在本机构建
`linux/amd64` 镜像，通过 SSH Manager 上传不可变制品，再由仓库内固定脚本完成备份、
候选门禁、切流、观察和回滚。**

- 不使用 GitHub Actions 或 GHCR 产物，不依赖浮动 Tag。
- 只替换应用容器；PostgreSQL、Redis、日志库及其卷保持共享且不重建。
- 日常切流不 reload 共享 Nginx Proxy；只对项目独立网关 graceful reload，不移动 IP 或网络别名。
- 生产切流、停止旧槽位和生产回滚分别需要明确确认。
- 服务器地址、域名、账号、密码、Token、Cookie 和 DSN 只保存在受限配置中。

仓库实现：

```text
deploy/blue-green/build-local.sh         本地构建和不可变制品
deploy/blue-green/release-remote.sh       服务器发布状态机
deploy/blue-green/protocol-stability-gate.sh 最终业务结果门禁
deploy/blue-green/docker-compose.slot.yml 应用槽位模板
Dockerfile                               runtime-local 镜像目标
```

## 2. 术语和不变量

- **物理槽位**：`blue`、`green`。
- **逻辑角色**：`production`、`candidate`、`standby`；不得根据颜色猜角色。
- **生产选择**：独立网关 `active/target.conf` 中的物理槽位；以响应头和实际版本确认接管，不根据颜色或历史别名推断。
- **source-production-clean-dist**：切流前线上版本最初构建的干净前端资源。
- **target-clean-dist**：本次构建且尚未合并历史资源的前端资源。
- **target-runtime-dist**：target-clean-dist 加上一代 source-production-clean-dist，最终嵌入二进制。

两个槽位必须共享 PostgreSQL、Redis、`SESSION_SECRET`、业务配置和应用网络；必须使用
不同容器名、日志目录、数据目录和 `NODE_NAME`。应用槽位不发布宿主机端口；
Linux 发布主机通过应用网络地址检查候选，版本检查在容器内执行。
独立网关 `new-api-internal-gateway` 独占 `0.0.0.0:19001`，与两个物理槽位接入 `APP_NETWORK`，
明确选择 `new-api-blue:3000` 或 `new-api-green:3000`，使用 Docker DNS 动态解析。
共享 Nginx 仅连接 `host.docker.internal:19001`；应用退出不得阻止共享入口启动。
`19001` 默认允许所有 IPv4 来源，鉴权沿用应用；局域网机器使用服务器可路由地址，
同机容器可继续使用 `172.17.0.1:19001`。
槽位容器统一使用 `unless-stopped` 重启策略，确保生产容器异常退出时自动恢复，同时让已经
完成观察并由发布脚本主动停止的旧槽位在 Docker daemon 重启后仍保持停止。

槽位及独立网关都只加入应用网络。Compose 是网络成员关系的完整来源；日常发布、回滚均不
执行 `docker network connect/disconnect`，不使用 `--ip`，不继承历史 `OLD_IP`。发布流程禁止执行：

```text
docker compose down
docker compose down -v
docker volume rm
docker system prune --volumes
```

## 3. 发布状态机

```text
NEW
 ├─> BUILT --------┐
 └─> BACKED_UP ----┤
                   v
                UPLOADED
                   v
                 STAGED
                   v
                  GATED
                   v
                CUTOVER
                   v
              OBSERVING_10M
                   v
                OBSERVED
                   v
                 FINALIZED
                   v
                 CLEANED
```

`BUILT` 与 `BACKED_UP` 可以并行。target-clean-dist 只服务下一次发布，可在镜像上传后
异步上传，但必须在 `FINALIZED` 前完成校验。每个远端子命令都必须可重复执行；已有产物
只有在实际 SHA、版本和运行状态复核通过后才能快速返回。

## 4. 一次性服务器配置

每个发布目录包含由部署端生成、权限为 `600` 的 `release.env`，以及服务器预置、权限为
`600` 的 `server.env`。`release.env` 不含凭据；`server.env` 只保存路径和受限运行配置
引用，不复制运行环境内容。

`server.env` 必须提供：

```text
BACKUP_ROOT APP_NETWORK PROXY_NETWORK PROXY_CONTAINER PUBLIC_STATUS_URL
POSTGRES_CONTAINER POSTGRES_USER POSTGRES_DB REDIS_CONTAINER NGINX_ACCESS_LOG
BLUE_DATA_DIR BLUE_LOG_DIR BLUE_NODE_NAME BLUE_PROJECT BLUE_RUNTIME_ENV_FILE
GREEN_DATA_DIR GREEN_LOG_DIR GREEN_NODE_NAME GREEN_PROJECT GREEN_RUNTIME_ENV_FILE
```

`PROXY_ALIAS` 已废弃，历史配置可保留但不再读取。`PROXY_NETWORK` 仅用于只读备份。
`GATEWAY_CONFIG` 默认 `/opt/docker_projects/new-api-internal-gateway/gateway.conf`；
`GATEWAY_CONTAINER` 默认 `new-api-internal-gateway`；`NGINX_PROJECT_DIR` 指向共享 Nginx 项目。
网关目录的 `active/` 整目录只读挂载到 `/etc/nginx/active`，禁止单文件挂载 `target.conf`，
否则原子替换后容器可能仍使用旧 inode。`target.conf` 初始化必须明确选择当前实际生产槽位。
将仓库 `trusted-proxies.conf` 复制到 `active/`，只将实际共享代理来源 CIDR 加入
`set_real_ip_from` 和 `geo` 两处；宿主机 DNAT 可能呈现应用网桥网关地址，必须从真实请求核实，
不能直接假定为共享代理自身网络。未配置时不信任转发头。公网经共享代理的原始客户端 IP/HTTPS
语义必须保留；直接访问 19001 的非受信客户端伪造转发头不得影响这两项。

蓝绿槽位复用同一份 `docker-compose.slot.yml`，通过上述变量区分。运行配置、Compose
模板和发布脚本不得包含明文凭据。

## 5. 本地不可变构建

### 5.1 预检

```bash
deploy/blue-green/build-local.sh self-check
```

目标提交必须已经推送到 `origin/dev`。脚本使用 `git archive`，工作区未提交文件不会进入
镜像。工具链版本、镜像 SHA 和构建日志写入发布制品，不在脚本中静默切换工具链。

### 5.2 准备上一生产版本资源

上一生产版本必须提供 Default 和 Classic 的 clean-dist 目录或 `.tar.zst`。读取顺序：

1. 本地按完整提交 SHA 缓存且 SHA 正确；
2. 服务器发布制品存在且 SHA 正确，下载到本地缓存；
3. 最后才重新构建上一生产提交。

不得把已经合并历史资源的 runtime-dist 当作 clean-dist，避免旧资源逐代累积。

### 5.3 构建

```bash
deploy/blue-green/build-local.sh prepare \
  --commit <完整提交SHA> \
  --previous-default <上一生产版本Default clean-dist目录或归档> \
  --previous-classic <上一生产版本Classic clean-dist目录或归档>
```

脚本固定执行：

1. 默认并行执行 Default 类型检查和构建、Classic 测试和构建；任一失败仍保留另一套日志，最后统一以非零状态终止；设置 `FRONTEND_PARALLEL=1` 时回退为串行；
2. 在合并旧资源前归档两套 target-clean-dist；
3. 合并一代 source-production-clean-dist；
4. 验证入口资源、精确版本和 chunk reload 标记；
5. 执行资源合并回归测试，并用 `scripts/go-test-packages.py` 从精确提交树生成根模块、`relaykit`、`tokenkit` 的显式包清单；发布验证包含根主包，不递归扫描依赖目录；保存清单并以 `-p 2`、`-parallel 2` 执行测试；
6. 使用固定 Go 工具链交叉编译：

   ```text
   GOOS=linux GOARCH=amd64 CGO_ENABLED=0 GOEXPERIMENT=greenteagc
   ```

7. 通过 Dockerfile 的 `runtime-local` 目标组装镜像，验证 OCI revision 和 `linux/amd64`；
8. 启动临时 SQLite 容器，验证精确版本和首页；
9. 使用 `docker save | zstd -T${ZSTD_THREADS:-2} -3` 生成 `.tar.zst`，执行 `zstd -t` 和 SHA-256；默认 2 线程，`ZSTD_THREADS=0` 显式恢复自动线程，实际值写入 `release.env`；
10. 写入不含凭据的 `release.env`。

同一提交的完整制品和 SHA 均正确时直接复用；只有显式 `--force` 才重新构建。
构建使用本次专用 Buildx Builder；Bun 安装缓存和 Go 编译缓存位于构建临时目录，
构建结束时随目录清除。Windows/Git Bash 本地可将 `TMPDIR=/c/BuildWork/new-api`
指向 SSD；生产 Linux 默认保留系统 `/tmp`，需要 SSD 临时盘时由调用环境显式设置。
Go 模块下载缓存及其他项目共享的 Docker 缓存不做全局清理。

默认资源预算为 `FRONTEND_PARALLEL=2`、`GO_BUILD_JOBS=2`、`GO_TEST_PARALLEL=2`、`GO_MAX_PROCS=4`、
`ZSTD_THREADS=2`。Default 与 Classic 前端默认并行构建，各自保留独立日志；机器内存不足时设置 `FRONTEND_PARALLEL=1` 回退为串行。构建日志记录最终预算，并写入 `release.env`；通过环境变量可按任务进程覆盖。
设置 `ZSTD_THREADS=0` 可恢复 zstd 自动线程。Default 或 Classic 任一失败仍保留另一套日志，并以汇总非零状态阻断后续资源合并、编译和镜像组装。
Go 编译缓存仍隔离于本次 WORK，
SSD 只改变临时目录所在介质，不改变缓存生命周期与 release identity。

Docker 构建要求启用 BuildKit，使用其内置 Dockerfile 前端支持稳定的 `RUN --mount=type=cache`
语法，不额外拉取 Dockerfile 前端镜像。缓存属于选定 builder，独立 builder 不自动复用默认
builder 的内容缓存，首次构建仍需访问基础镜像和依赖源。完整 Docker 构建的版本优先级为
非空 `VERSION`、非空 `--build-arg RELEASE_VERSION=...`、`dev-local`；Default 解析的版本文件
同时交给 Go 编译，确保前后端一致。Classic 和 backend-only 构建采用同一优先级，
正式 `runtime-local` 的宿主机版本与 OCI 标签契约保持原样。

### 5.4 Windows 日常验证入口（非发布）

在当前工作副本运行：

```powershell
pwsh -NoProfile -File ./scripts/dev-build.ps1 -Task test
pwsh -NoProfile -File ./scripts/dev-build.ps1 -Task all
```

入口从 PATH 解析所需工具，也接受 `-GoBin`、`-BunBin`、`-PythonBin` 指定可执行文件；
仅检查当前任务用到的工具。缓存默认位于 `$env:LOCALAPPDATA/new-api/cache`，可用
`-CacheRoot`、`-BuildTemp` 指向项目专用 SSD 目录。并发通过 `-GoMaxProcs`、
`-GoBuildJobs`、`-GoTestParallel` 调整，默认分别为 4、2、2。所有环境变量在成功或失败后恢复，
不修改全局 Go 配置、系统 PATH 或其他项目缓存。

`test` 保留日常跳过根主包的行为；`all` 先顺序安装、验证和构建两个前端，更新本地嵌入入口，
再执行包含根主包的三模块测试。若当前 `VERSION` 为空，日常前端验证使用
`dev-<当前12位提交>-local` 标识，不改写版本文件，也不冒充正式发布版本。日常嵌入目录保留已有哈希资源，支持重复构建；它不是发布所需的
clean-dist。该入口既不创建发布制品，也不提交、推送或部署；正式发布继续使用上面的精确提交流程。

## 6. 上传与备份

只通过 SSH Manager 上传：

- `release.env`；
- 镜像 `.tar.zst`；
- `release-remote.sh`、`gateway_control.py`、`protocol-stability-gate.sh`、`low-traffic-evidence.py`、`ai-gate-review.py`、`retention.py`（必须同提交、同目录上传）；
- `docker-compose.slot.yml`；
- 两套 target-clean-dist 归档。

远端文件权限设为 `600`，脚本设为 `700`。镜像是候选启动的关键路径；target-clean-dist
可以稍后上传。

脚本上传后先执行：

```bash
./release-remote.sh self-check
./release-remote.sh doctor
./release-remote.sh status
```

数据库备份可以与本地构建并行，但候选启动前必须通过：

```bash
./release-remote.sh backup
```

备份包括 PostgreSQL custom-format dump、SHA-256、`pg_restore -l`、脱敏运行快照、容器、
镜像、应用网络、代理网络和 Nginx 配置。数据库 dump 保留 `public.logs` 和
`public.conversation_logs` 的表结构、索引及约束，但通过 `--exclude-table-data` 排除这两张
高容量日志表的行数据；恢复后这两张表为空，其余表的结构和数据正常恢复。排除清单随备份
保存并与 restore list 交叉校验，清单变化时不得复用同一 release 的旧备份。新备份校验成功
前不得删除旧备份；发布及观察期间保留已有恢复资产，发布决策完成后通过第 12 节的显式清理步骤收敛为一份。

## 7. 候选槽位与门禁

```bash
./release-remote.sh stage
./release-remote.sh gate
./release-remote.sh cutover --dry-run
./release-remote.sh rollback --dry-run
```

`stage` 自动识别 production，重建另一物理槽位。候选必须只加入应用网络，并满足：

- 精确镜像 revision、版本和 `linux/amd64`；
- `running/healthy`、零重启、未 OOM；
- 不发布宿主机端口，独立目录和 `NODE_NAME`；
- PostgreSQL、Redis 和共享运行配置可用；
- 当前入口资源可访问；
- 缺失 `/static/` 资源返回 `404` 和 `Cache-Control: no-store`；
- 去除 `nginx -T` 成功诊断行后，Nginx 配置 SHA 与备份一致；
- 最近日志没有 panic、fatal、OOM 或连接失败。

全量旧资源使用本地文件和 SHA 校验，不通过 HTTP 批量请求，避免触发
`GlobalWebRateLimit`。HTTP 只验证入口资源和少量代表性旧资源。

提交级 Go、前端、订阅、日志等业务回归及本次改动的专项验收在隔离的本地环境完成，
不在生产候选重复运行，也不修改共享生产配置。
对计划使用的真实业务探测，应先在旧版与候选的应用网络地址
使用同一账户、模型、协议及请求条件对照；有超时、格式错误或结算异常时先归因，不将
未解释的异常留到切流后再作为“未发现新增问题”的证据。

## 8. 切流

取得明确确认后：

```bash
CONFIRM_CUTOVER=<release-id> ./release-remote.sh cutover --execute
```

脚本使用发布锁和网关事务锁，先持久化角色状态，再验证完整候选网关配置，原子替换
`active/target.conf` 并平滑 reload 独立网关。HTTP 响应中的 `X-New-API-Slot` 和版本必须同时
匹配，避免同版本双槽位迁移误判。正常切流和回滚复用 `gateway_control.py`，失败会恢复原选择并
验证原入口；恢复失败单独记录，不吞掉错误。重复执行复核真实生产归属后返回 `already-complete`。

切流后必须验证：

- 两个槽位的容器 ID、网络成员和地址均未因切流改变；
- 新请求指向目标物理槽位，旧槽位保持运行和网络连接；
- Nginx 内部和公网均返回目标版本；
- Nginx 配置哈希未变。

旧网关 worker 保留已有 SSE/WebSocket 连接；观察结束后还必须确认旧 worker 已排空，才能停止
旧槽位。`DRAIN_TIMEOUT_SECONDS` 默认 60 秒，超时保留旧槽位，稍后重试 finalize；不强制中断长请求。

## 9. 观察与完成

切流成功后，旧槽位继续运行，进入不少于十分钟的观察窗口：

```bash
./release-remote.sh observe --seconds 600 --interval 30
```

脚本以单调递进的截止时间控制观察窗口，在切流后立即检查，并每 30 秒检查健康、重启、
OOM、Nginx 内部版本、有限公网版本和配置哈希；到达 600 秒后再执行最后一次检查，避免以
“检查次数 × 间隔”代替真实持续时间。观察状态和实际耗时写入固定结果文件。任何检查失败
都会把观察结果标记为失败并保留旧槽位运行。实际 access log 的样本数和 5xx 应记录在
发布结果中；共享日志没有 `$host` 时，非零 5xx 只能视为无法归因，不能推断为本应用错误。

观察保留原始全量 HTTP 5xx 指标，并调用现有 `protocol-stability-gate.sh`。
仅经独立证据确认非本项目导致的上游503，可从回归比较中排除；不得凭503状态、
“上游不可用”文本或某个渠道名称自动豁免。审查记录写入本次发布的
`state/verified-upstream-503.json`，每项含 `request_id` 和非空 `evidence`：
evidence 应引用对应上游 trace、原始记录位置和排除本项目原因的核验结论，不含凭据。
脚本还要求该请求在实际观察窗口内、最终数据库记录为失败、收到真实上游HTTP503，
且未提交业务负载、未部分结算；缺少证据或本地错误仍阻断。已确认外部错误单独计数，
不转成成功，不用于补足业务样本。旧日志没有传输状态证明时不自动豁免。

业务门禁以两个槽位的访问日志 request_id 确定窗口，再读取对应的尝试和最终记录，
避免数据库写入时间与访问日志边界不一致造成漏算。额外等待300秒结算，不计入600秒
健康观察时长。选路前明确拒绝单独记录，不标记为待结算，不改变客户端模型名称或返回。
本次主动探测的 request_id 必须逐条写入 `state/synthetic-request-ids.txt`，不用于稀释自然业务。

业务比较保留 Chat、Responses、Messages、Gemini 协议、流式标志、首个渠道及历史模型维度；
同一请求只归属一个窗口和首个触达渠道，其最终结果可来自重试后的其他渠道。
仅非中间最终记录参与结果统计；部分流失败消费不是成功，旧版正常 EOF 不强求终止事件。
取消、429、转换错误、流式错误和原始错误是否留存分别记录；仅有原始错误文本不等于
已证实上游归因。应用日志中的显式取消不充当消费成功，无取消证据的 HTTP 200 缺少最终
记录则阻断。未结算记录和观察期本地转换错误继续阻断。
任一窗口缺少历史上游模型时，仅将对应协议、流式、渠道、客户端模型的两个窗口对称
合并为 legacy_client_model；保留原始明细，不猜测历史映射，也不只比较有模型名的成功记录。
模型记录完整且两侧样本均不少于10的分组继续独立比较，阈值仍为2个百分点。
协议/流式原始汇总始终展示；仅两个窗口的渠道/模型请求权重完全一致时参与门禁。
权重变化时标记 diagnostic/traffic_mix_changed，避免辛普森悖论；仍逐个比较足量分组，
不把消失渠道视为成功。若没有足量可比分组，继续返回 inconclusive。
候选未结算及本地转换错误优先处理，不因流量权重变化而豁免。
缺少自然流量的协议标记 not_observed，稀疏分组标记 insufficient_samples，而不是业务失败；
两者均不宣称生产覆盖。整个窗口没有任何足量可比分组仍阻断；已足量分组回归仍阻断，
不得用其他模型改善抵消。全协议兼容能力由本地四协议HTTP矩阵覆盖，生产另行验证真实
Chat/Responses流式与非流式业务；主动探测不混入自然流量统计。
未映射的正常消费复用既有 model_name 契约；不根据当前渠道配置推算历史错误的上游模型。

修订门禁的本地回归使用专用 PostgreSQL 容器（禁止指向业务数据库）：

```bash
GATE_TEST_POSTGRES=<隔离测试容器> python3 -m unittest discover -s deploy/blue-green/tests -v
```

只有当前 release、当前生产容器和当前版本存在成功结果，且请求观察时间与实际耗时均不少
于 600 秒，`finalize` 才允许继续。取得停止旧槽位确认后：

```bash
CONFIRM_FINALIZE=<release-id> ./release-remote.sh finalize --execute
```

`finalize` 首先验证实际生产归属并等待网关旧 worker 排空，再把旧槽位重启策略校正为 `unless-stopped`，停止旧槽位容器，释放其
CPU 和内存占用，并确保 Docker daemon 重启后不会意外拉起；容器元数据、可写层和旧镜像
继续保留用于快速回滚。停止后连续验证新槽位健康、零重启、未 OOM、Nginx 内部版本和
公网版本。验证通过后，`finalize` 暂时保留两个槽位镜像，再按第 12 节执行服务器保留策略。
部署执行端按第 13 节清理本地资源；不得清理其他服务的 dangling 镜像或共享构建缓存。

## 10. 回滚

### 观察证据分级（2026-09-08）

协议比较退出码为 `0=passed`、`1=failed`、`3=inconclusive`。
样本充分且观察下降未超过既有 2 个百分点时沿用通过规则；超过阈值时，使用
Bonferroni 校正的双侧 Wilson 比例区间，仅当前窗口上界低于基线下界
且差值仍超过阈值，才认定有统计支持的下降；否则待判定而非通过。
具体比较为 `pre_lower - post_upper > 0.02`，同时控制所有分组及两个比例区间。
此计算假设请求近似独立，不构成代码因果证明；不得将缺少显著性当作等价性证明。
仅基线记录不完整归为待判定，候选缺失结算或本地转换错误仍失败。
覆盖不足继续展示，整个窗口无可比分组归为待判定；自动收尾仍只接受 passed。

观察结论与发布处置分离：`observation.result` 只记录 `passed`、`failed` 或
`inconclusive`，不得被人工改写。完整观察窗口结束后，如果候选健康、版本、账务、协议和
HTTP 硬门禁全部通过，但自然流量仍不足以完成统计比较，发布负责人可以显式接受
证据不足并完成收尾：

```bash
CONFIRM_FINALIZE=<release-id> \
ACCEPT_INCONCLUSIVE=1 \
ACCEPT_REASON="低流量但健康和硬门禁均通过" \
./release-remote.sh finalize --accept-inconclusive --execute
```

该路径只允许 `inconclusive`，禁止接受确定性 `failed`；要求理由非空且不超过 256 个字符。
脚本还复核本次候选门禁、`bounded.result` 为 `hold`、协议待判定，以及未归因 HTTP 5xx 为零。
主动探测失败也要单独审查并记录，不因样本被排除于自然业务比较之外而自动放行。
它写入独立的 `state/decision.result` 和 `state/final.result`，保留原始观察结论，
并在状态查询中显示 `release_decision=accepted_inconclusive`。`--dry-run` 会执行同样的
身份、时长和健康校验，不产生终态记录。

发布端上传同提交的 `observe-bounded.sh`，执行 `bash ./observe-bounded.sh`。
包装脚本默认只执行预定的一轮 600 秒观察，证据不足写入
`result=evidence_inconclusive ... action=hold`，并将包装层退出码转换为 0。
执行端必须读取 `state/bounded.result`，不得把原始观察退出码 3 或包装层的非失败退出码
当作回滚信号；只有确定性回归才进入 `action=rollback`。这样可以避免 `set -e` 或通用
非零处理把“证据不足”误判为候选版本故障。
仅当执行前设置 `ADDITIONAL_DIAGNOSTIC_OBSERVATION=1` 时，才追加一次
600 秒诊断观察及结算等待，保留原结果，不覆盖首次记录、不循环重试直到通过。
第二次观察仍需独立标注；它用于补充诊断而不是重复显著性检验获取放行机会。
首次待判定的发布不得仅凭第二窗口碰巧通过而 finalize：未获得独立对照证据时，
保持候选版本处于 hold，记录 `evidence_inconclusive`，不称为新版代码故障。
默认仍保持 hold；如业务策略要求恢复旧版，必须显式设置
`ALLOW_INCONCLUSIVE_ROLLBACK=1` 并记录人工决策，不能由观察包装层自动触发。
如业务策略要求保留候选版本，则使用上面的 `--accept-inconclusive` 收尾路径，
不得把处置记录伪造为统计通过。
确定性业务回归、健康、版本、账务和整体 HTTP 门禁保持原有强度。


取得明确确认后：

```bash
CONFIRM_ROLLBACK=<release-id> ./release-remote.sh rollback --execute
```

回滚读取切流时的角色状态文件，不根据颜色猜测。旧槽位已停止时自动启动并等待健康，
再切换独立网关目标、校验槽位响应头和原版本；不操作网络。PostgreSQL、Redis 和共享 Nginx 配置不回滚。

## 11. 发布记录与恢复

每次发布保留：提交 SHA、版本、工具链、镜像 ID、OCI revision、各归档 SHA、备份目录、
阶段结果、槽位身份、网关事务、观察区间、旧槽位状态和回滚命令。所有记录脱敏。

网关切流的 `active/transaction.json` 记录 prepared/switched/restored/restore_failed。
中断后先运行 `doctor`；prepared 或磁盘/响应归属不一致时停止后续发布和清理，执行：

```bash
CONFIRM_RECOVER=<release-id> ./release-remote.sh recover --execute
```

恢复只处理网关未完成事务，核对旧容器 ID 和版本后恢复旧选择，不自动删除资源或回滚数据库。
目标文件通过 fsync + 同目录 rename 写入，因此主机重启时始终读取完整的旧选择或新选择。

失败后先执行 `status`，从最近已验证阶段继续。禁止重新执行已经验证的数据库备份、镜像
导入或生产切流。发布脚本、Compose 模板、`release.env`、阶段结果和 SHA 都作为本次制品
保留，服务器终端不得临时拼接另一套发布逻辑。

### 低流量交付证据（显式启用，2026-09-08）

没有生产样本不等于代码故障，也不等于成功率已验证。默认仍保持 strict/inconclusive。
本次发布需要低流量交付时，可仅在该 release 的 `server.env` 设置
`ALLOW_LOW_TRAFFIC_RELEASE=1`，不修改应用运行配置。必须提前选定观察时长，不能循环检验直到通过。

只有协议门禁明确 `no_comparable_traffic`，且不存在分组成功率下降待判定、未结算、
本地转换错误、候选自然业务失败或任何观察期 HTTP 5xx，才校验交付证据：
Chat/Responses各流式与非流式四项真实探测均有非空输出、完成标记、唯一成功消费记录；
流式状态ok且settled。每项request_id与切流后当前候选容器的同路径HTTP200访问记录对应。
缺失文件、旧槽位探测、重复请求、部分结算、错误或覆盖不全均不接受。

通过后记录 `observation=passed evidence_mode=verified_low_traffic`，原业务统计仍保留
inconclusive/not_observed，不能宣称自然流量成功率无回归。健康、版本、账务、授权、
至少十分钟真实观察和回滚资产要求不变；没有基线时不允许任何HTTP5xx。

### 固定门禁、专项验收与 AI 审查（2026-09-08）

采用三层判断，不引入额外模型服务：固定门禁保护健康、版本、协议和结算；
每次发布根据 diff 选择专项验收；发布执行者依据证据做 AI 归因并保存审查记录。
使用 [发布审查模板](release-ai-review.md)，AI 不得把固定门禁失败改为通过。

鉴权模块只增加固定原因诊断，不改权限条件、客户端响应、错误分类或重试。
HTTP 原始 403 仍记录；只有同 request_id 的应用固定原因日志与实际 GIN 403 对应，
且本次发布事先审查该原因，才可在低流量交付中作为预期拒绝，不再一律误判成业务故障。
正常授权请求仍必须成功；权限相关变更还需旧版/候选相同条件对照，不能用拒绝标记自证正确。

本次 release 的 `server.env` 可设置 `EXPECTED_POLICY_REJECTION_REASONS`，逗号分隔，
默认空、不排除任何拒绝。固定可审查原因：`auth_user_disabled`、`auth_ip_not_allowed`、
`auth_group_not_allowed`、`auth_group_retired`、`auth_channel_override_denied`。
只允许经对照验证且记录证据的原因；禁止按整个状态码或模糊日志文案豁免。
未知原因、缺失/重复 request_id、数量不一致、未知 403、401/429/5xx、转换错误、
失败或缺失结算继续阻断；已有独立上游故障审查规则不扩大。
原始计数与统计覆盖不足保留，交付通过不等于自然流量统计无回归。
拒绝诊断不采集对话正文、图片、令牌或 IP。所有设置只作用于该次发布的验收，不改业务配置。


### 已审查上游 503 的 SSE 传输边界（2026-09-09）

已确认独立上游故障的逐请求审查，同样适用于 HTTP 已提交为200、但尚未向客户端输出业务负载的SSE失败。
必须同时存在固定窗口内的最终失败记录、admin_info.upstream_status_code=503、stream_status.status=error、
app_http_committed=true，并保持转换错误、已提交业务负载、部分结算、缺失传输证据继续阻断。
外部原因仍需独立对照证据和非空审查记录；不能凭状态码、模型名称或错误关键词自动豁免。

这类请求保留在 verified-upstream-503.tsv，新增 http_status 列区分HTTP503和SSE内503，
仅从回归归因中排除，不算业务成功、不补足样本。HTTP原始200/503数量保持不变；
verified-upstream-counts.txt只统计真实HTTP503，避免从零HTTP5xx中错误减去SSE失败数。
低流量交付其他条件、事前固定观察窗口、退款与真实错误阻断不变。应用错误分类和重试规则不变。


## 12. 发布结束后的单版本保留约束

这是 new-api 的项目专属保留策略：发布、观察和故障归因期间保留新旧两套；
完成发布决策并明确授权删除旧回滚资产后，只保留实际生产版本和最新一份已验证备份。
“镜像最新”按网关实际生产归属和镜像身份判断，不按镜像创建时间判断。
本节取代发布结束后继续保留旧镜像的默认约定，不改变观察期间的保护要求。

固定保留数量为 1，不增加后台 UI、保留天数或数量配置。执行入口：

```bash
./release-remote.sh cleanup --dry-run
CONFIRM_CLEANUP=<release-id> ./release-remote.sh cleanup --execute
```

清理准入与原始门禁结果分开：

- 新版通过同 release、同容器、同版本的不少于600秒观察，可在正常 finalize 后执行清理。
- 成功回滚后，以本 release 的 `rollback.result` 和实际生产身份为准，保留恢复后的旧版，清理失败候选。
- 已完成600秒观察但结果 failed/inconclusive 时，默认拒绝清理。只有用户明确接受当前版本并授权
  放弃旧版快速回滚，执行者才能增加 `--accept-current`，仍须提供本 release 的 `CONFIRM_CLEANUP`。
  仅“不回滚”不构成删除授权；判断依据和用户决定保存在本 release 的审查记录。
  `cleanup.result.json` 记录 `decision=accepted_by_user`，不修改 `observation.result`，不伪造 passed。
- 未完成观察、身份不匹配、生产不健康、备份损坏、共享镜像引用或存在更新 release，均拒绝清理。

清理与 backup/stage/gate/cutover/observe/finalize/rollback 共用服务发布锁，备份还使用原备份锁；
锁忙时退出，不打断正在执行的发布。先写 `state/cleanup.plan.json`，重新核对身份和文件清单后，
先核对网关生产归属并确认旧 worker 排空，再依次停止旧槽位、复查生产、删除旧容器、删除旧镜像及旧备份和旧制品。禁止 force/prune 和卷删除。

只处理受管资源：精确 `new-api` 镜像仓库、两种槽位名、`new-api-backups` 下标准 release 目录、
`new-api-artifacts` 下标准 release 的镜像及两主题 clean-dist 归档。拒绝符号链接和路径越界；
非标准历史文件不猜测归属、不自动删除。镜像被其他容器或其他仓库标签引用时整体阻断。

生产版本保留镜像归档及 Default/Classic clean-dist 三份必要制品，供下次构建使用；
最新备份必须先校验 SHA 并通过 `pg_restore -l`。最新备份损坏时停止，不悄悄删除它或退选旧备份。
历史发布的审计记录、配置元数据、数据卷和日志目录不属于本清理范围。

清理完成记录 `rollback_available=false`；旧槽位不存在是合法状态，`status` 显示 absent，
下一次 `stage` 由 Compose 创建缺失槽位。清理后的旧 release 回滚入口在操作网络前明确拒绝。
清理错误独立记录为失败，不触发应用回滚，也不重跑观察窗口；修复阻塞原因后可幂等重试。
带有自动回滚 ERR trap 的发布执行器必须显式捕获清理退出码，不能把清理接入原回滚分支：

```bash
cleanup_rc=0
CONFIRM_CLEANUP=<release-id> ./release-remote.sh cleanup --execute > state/cleanup.log 2>&1 || cleanup_rc=$?
printf '%s\n' "$cleanup_rc" > state/cleanup.exit
```

本地临时制品仍按部署 manifest 清理，服务器保留策略不能替代本地清理。

## 13. 部署执行端本地清理

每次发布结束（新版完成发布或旧版成功恢复）后，确认远端已保存实际生产版本的镜像归档、
Default/Classic clean-dist 且 SHA 校验通过，发布决策与回滚证据已记录，再执行：

```bash
deploy/blue-green/cleanup-local.sh --release-dir "$HOME/.cache/new-api-deploy/releases/<完整提交前12位>" --dry-run
deploy/blue-green/cleanup-local.sh --release-dir "$HOME/.cache/new-api-deploy/releases/<完整提交前12位>" --execute
```

未完成观察、待决策或上传未校验时保留本地归档供恢复和重试。清理命令只接受标准发布目录
及与提交匹配的 `release.env`，先校验现存归档 SHA 和本地镜像身份，再移除该发布的三份
归档、本地镜像标签及专用 Builder；保留小体积 manifest 和构建日志以便审计、失败重试。
镜像被其他容器引用时不强制删除；清理失败独立记录并在解除引用后重试，不触发生产回滚。
远端 `cleanup` 与本地清理互不替代；不执行 `docker system prune`、全局 Buildx prune、
卷删除或共享 Go 模块缓存清理。下一次发布需要的 clean-dist 由远端已校验制品恢复。仓库工作区的过期临时目录使用受限清理器，默认只读预览：

```bash
deploy/blue-green/cleanup-workspace.sh --dry-run
deploy/blue-green/cleanup-workspace.sh --min-age-hours 24 --execute
```

该清理器只处理 `.deploy-staging-*`、`.local-tests/build-temp/*`、`.local-tests/build-input/*`、
`build-temp/*` 和 `build-input/*` 中超过保留时间的目录；不会删除 `artifacts/`、`release-*`、共享缓存、
Docker 卷或用户文件。

### 13.1 一次性授权与后台观察

Agent 执行发布前应一次性收集本批次的切流、finalize 和清理授权，并把 release-id、提交 SHA、
允许动作及失败处理写入发布记录。脚本仍必须在每个动作前复核门禁、生产身份和回滚条件；
一次性授权只用于避免重复询问，不能跳过验证。观察使用后台任务和 `state/observation.*` 轮询，
不得持有交互会话等待十分钟，也不得为了得到 `passed` 重复观察窗口。

## 14. 网关路由迁移与冷启动验收（2026-10-07）

网关配置单独部署，不随应用槽位更新、停止或清理。文件为
`deploy/blue-green/docker-compose.gateway.yml` 和 `gateway.conf`。
在网关目录的受控 `.env` 中指定 `GATEWAY_IMAGE=nginx@sha256:<已验证摘要>`
及 `APP_NETWORK=<现有应用网络>`。先在 `active/target.conf` 中写入经过核实的当前槽位，例如：

```nginx
set $deployment_slot new-api-blue;
```

首次迁移需备份网关配置和容器身份，因增加目录挂载、改接应用网络而只重建本项目网关，保留原
镜像摘要、端口、资源限额和重启策略；共享 Nginx、应用、数据库及 Redis 不重建。执行前验证：

```bash
docker compose -f docker-compose.gateway.yml config --quiet
docker compose -f docker-compose.gateway.yml run --rm --no-deps gateway nginx -t
docker compose -f docker-compose.gateway.yml up -d --no-build
```

发布主机默认为 `INTERNAL_GATEWAY_URL=http://127.0.0.1:19001`。
`proxy_version` 从共享 Nginx 容器连接稳定网关，并交叉核对宿主机入口的实际槽位与版本。
`doctor` 同时检查配置源漂移、遗留应用直连、固定 IP、网关目录挂载和生产健康。
网关使用物理槽位名动态解析，不依赖任何容器 IP。网关关闭响应缓冲与请求缓冲，
保留 URI/查询参数、Authorization、WebSocket 和长时间 SSE，不自动重试推理请求。
显式 rollback 允许当前失败槽位的状态接口不可用：依据持久目标和镜像版本标记识别来源，
仍要求恢复目标健康、版本匹配；不因后续公网探测失败又切回已失败的新版本。

首次迁移顺序：
1. 获取应用发布锁，保存原网关、共享 Nginx 配置源与线上配置、网络元数据及哈希。
2. 在本机临时端口验证新网关，随后迁移原 19001 网关；此时公网仍保留原路径。
3. 使用共享 Nginx 发布事务把本项目域名统一指向 `host.docker.internal:19001`；漂移须先逐项核实。
4. 验证公网/内部入口及无关域名，等待共享 Nginx 旧 worker 排空后，才移除应用的遗留代理网络连接。
5. 部署同一套发布工具，运行 doctor；旧的 IP/别名脚本因不再存在代理网络生产别名而停止准入。
6. 使用隔离 Docker 环境验证真实 cutover/rollback 函数、长 SSE 跨切流、未完成事务恢复、
   网关先启动/后端缺席/后端重新出现，以及网络地址改变后的恢复。
7. 线上复核容器、镜像、挂载、数据库身份不变和实际入口响应；主机重启演练需维护窗口，
   不把隔离冷启动测试表述为已经重启生产主机。

日常发布不再产生网络交接窗口。网关 graceful reload 也不等于端到端绝对零中断：客户端、
Cloudflare 超时及上游失败仍分别验证，不自动重放推理请求。
