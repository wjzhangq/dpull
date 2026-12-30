# dpull 开发文档

> 一个支持断点续传、多连接并发、mirror 域名重写的 Docker 镜像下载工具。同仓库的 `mpull` 用同一套下载引擎拉取模型仓库。

| 项目 | 内容 |
|---|---|
| 命令名 | `dpull`（Docker 镜像）、`mpull`（Hugging Face / HF-Mirror / ModelScope 模型） |
| 语言 | Go（版本见 `go.mod`，目前 1.25） |
| 目标平台 | Linux (amd64/arm64)、macOS (amd64/arm64)、Windows (amd64) |
| 分发方式 | 单文件静态二进制（`CGO_ENABLED=0`），打 tag 后由 GitHub Actions 构建并发布 Release |
| License | Apache-2.0 |

---

## 1. 背景与目标

### 1.1 现状问题

现有工具在国内网络环境下拉取大镜像（10GB+ 的 CUDA / 推理框架镜像）时存在明显短板：

| 工具 | 断点续传 | 多连接 | mirror 重写 | 免装 Docker | 进度显示 |
|---|---|---|---|---|---|
| **dpull** | **字节级** | **是** | **是** | **是** | **有** |

核心痛点：一个 18GB 的镜像，单层可能有 6GB，网络抖动导致中断后所有工具都要重下整层甚至整个镜像。

### 1.2 设计目标

1. **字节级断点续传** — 对标 `aria2c -c`，中断后从分片粒度恢复
2. **多连接并发** — 对标 `aria2c -x8 -j3`，单层多连接 + 多层并行
3. **镜像身份与下载通道解耦** — 通过 mirror 加速下载，但导入后显示的是原始镜像名
4. **免 Docker 依赖** — 纯 registry HTTP API 实现，产物可 `docker load`，也可输出 OCI layout 或直接推送到私有 registry
5. **不把磁盘写满** — 下载前检查空间，缓存有上限
6. **跨平台单文件分发** — 内网机器 scp 过去就能用

### 1.3 非目标

- 不做镜像构建（build）
- 不做镜像运行（run）
- 不替代 registry（不做长期存储）
- 不做镜像内容扫描 / 签名验证

---

## 2. 核心概念

### 2.1 Canonical Name 与 Mirror 分离

**这是 dpull 最核心的设计原则。**

用户在命令行永远书写镜像的**真实名称**（canonical name），mirror 仅作为下载通道存在，不参与镜像身份的构成。

```
用户输入:   docker.io/lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux
                          │
                          ├─── 身份 (Identity) ──→ 写入 manifest.json 的 RepoTags
                          │                        或 OCI index.json 的注解
                          │                        docker load 后显示的名字
                          │
                          └─── 通道 (Transport) ─→ 经 mirror 规则改写为实际请求地址
                                                   docker.1ms.run/lmsysorg/sglang:...
```

```bash
# 身份与通道分离
dpull -m docker.1ms.run docker.io/lmsysorg/sglang:v1
docker load -i sglang_v1.tar
# → 显示 lmsysorg/sglang:v1
```

**收益**：CI 里的镜像引用、k8s 的 `image:` 字段、docker-compose 文件全部保持不变，只在拉取环节切换 mirror。换加速源不需要改任何业务配置。需要换名字时用 `--name`。

### 2.2 Mirror 地址与路径

`-m` 写镜像站地址或内置简称，可以带固定的路径前缀（`host/prefix`），`http://` / `https://` 前缀会被去掉。镜像自己的仓库路径接在后面：

| Mirror 类型 | `-m` 写法 | 实际请求（输入 `docker.io/lmsysorg/sglang:v1`） |
|---|---|---|
| 1ms.run、南大镜像站 | `docker.1ms.run` | `docker.1ms.run/lmsysorg/sglang` |
| 华为 SWR ddn-k8s | `HOST/ddn-k8s/docker.io` | `HOST/ddn-k8s/docker.io/lmsysorg/sglang` |
| Harbor Proxy Cache | `HOST/dockerhub-proxy` | `HOST/dockerhub-proxy/lmsysorg/sglang` |
| 阿里云个人版 | `HOST` 加 `--mirror-path 'myns/{name}'` | `HOST/myns/sglang` |

不能写成“前缀 + 仓库路径”的布局用 `--mirror-path` 模板。写了模板时，路径完全由模板渲染，`-m` 里的前缀不再使用。模板变量：

| 变量 | 示例值（输入 `docker.io/lmsysorg/sglang:v1`） |
|---|---|
| `{registry}` | `docker.io` |
| `{repo}` | `lmsysorg/sglang` |
| `{namespace}` | `lmsysorg` |
| `{name}` | `sglang` |
| `{tag}` | `v1` |
| `{digest}` | `sha256:...`（若按 digest 引用） |

> **注意**：Docker Hub 官方镜像（如 `nginx`）的 canonical repo 是 `library/nginx`。dpull 内部统一补全为 `library/nginx`，`{namespace}` 为 `library`，`{name}` 为 `nginx`。

### 2.3 内置镜像站与自动切换

内置 5 个 Docker Hub 镜像站（`dpull mirrors` 列出）：

| 简称 | 地址 | 层级 |
|---|---|---|
| `1ms` | `docker.1ms.run` | primary |
| `xuanyuan` | `docker.xuanyuan.me` | primary |
| `daocloud` | `docker.m.daocloud.io` | backup |
| `hubfast` | `free.hubfast.cn` | backup |
| `dockerproxy` | `dockerproxy.net` | backup |

选择逻辑（`cmd/dpull/fetch.go` 的 `prepareFetch`）：

- 写了 `-m`：只用这一个站，不查内置列表。
- 镜像不在 docker.io，或 `--auto-mirror=false`：直连原始 registry。
- 否则先访问 docker.io（manifest 请求超时 12 秒）。只有连不上（可达性错误）时才切镜像站：primary 两个站并发探测，谁先返回 manifest 用谁；都失败再并发探测 backup。
- 选定的来源之后，其余站作为逐层的备用来源：某一层遇到网络错误或 sha256 校验失败，这一层换到下一个来源重下，其它层不受影响。

任务会记录实际使用的镜像站，`dpull resume` 时沿用。

---

## 3. CLI 设计

### 3.1 基本用法

```bash
dpull [flags] IMAGE
```

```bash
dpull docker.io/lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux

dpull --platform linux/arm64 \
      --mirror docker.1ms.run \
      docker.io/lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux
```

### 3.2 完整 Flag 列表

以下与 `cmd/dpull/*.go` 中的 cobra 定义一致。全局 flag 对所有子命令有效，下载 flag 只用于 `dpull IMAGE`。

#### 全局

| Flag | 缩写 | 默认 | 说明 |
|---|---|---|---|
| `--config` | | `./dpull.yaml` 或 `~/.dpull/config.yaml` | 配置文件路径 |
| `--cache-dir` | | `~/.dpull/cache` | 缓存与任务状态目录 |
| `--cache-max-size` | | 不限制 | 缓存上限，如 `100G`，超出时按 LRU 回收 |
| `--platform` | | 宿主机平台 | `os/arch[/variant]`；多个用逗号分隔，此时切换为 `--format oci` |
| `--mirror` | `-m` | 无 | 内置简称或镜像站地址（可带前缀） |
| `--mirror-path` | | 空 | 路径模板，见 2.2 |
| `--auto-mirror` | | true | docker.io 连不上时自动试内置镜像站 |
| `--connections` | `-x` | 8 | 单个 blob 的连接数 |
| `--jobs` | `-j` | 3 | 并发下载的 blob 数 |
| `--min-split-size` | | 20971520（20MiB） | 小于此字节数的 blob 不分片 |
| `--max-retries` | | 10 | 单分片最大重试次数 |
| `--proxy` | | `DPULL_NETWORK_PROXY`、配置文件或 `HTTP_PROXY` | HTTP 代理，如 `http://127.0.0.1:7890` |
| `--plain-http` | | false | 访问源 registry 用 HTTP（仅测试用） |
| `--progress` | | `bar` | `bar` / `plain` / `json` / `none` |

#### 下载与输出

| Flag | 缩写 | 默认 | 说明 |
|---|---|---|---|
| `--output` | `-o` | 自动命名 | 输出路径。OCI 格式下以 `.tar` 结尾写 oci-archive，否则写目录 |
| `--name` | | 同 IMAGE | 写入产物的镜像名；默认文件名也按它生成 |
| `--format` | | `docker` | `docker`（docker-archive，可 load）/ `oci`（OCI layout） |
| `--all-platforms` | | false | 下载 index 中的全部可运行平台，切换为 `--format oci` |
| `--continue` | `-c` | false | 继续中断的下载（不加也会自动续传同一任务） |
| `--force` | | false | 任务存在也重新开始；manifest 变了时用它重来 |
| `--check-integrity` | | true | 每层下载后校验 sha256 |
| `--keep-cache` | | false | 产物写好或推送成功后保留缓存和任务 |
| `--no-space-check` | | false | 跳过下载前的磁盘空间检查 |
| `--push` | | 无 | 下载后推送到这个 registry 引用；不写 `-o` 时不生成文件 |
| `--push-insecure` | | false | 推送时跳过 TLS 证书校验 |
| `--push-plain-http` | | false | 推送时用 HTTP |

`--push-insecure` 和 `--push-plain-http` 必须和 `--push` 一起用。

自动命名规则（`archive.GenerateOutputPath`）：取镜像名最后一段，`:` 换成 `_`，去掉 digest；平台写成 `os/arch` 且不是 `linux/amd64` 时加 `_<arch>`，最后加 `.tar`。例如 `sglang_v0.5.15.post1-cu130-runtime-linux_arm64.tar`。OCI 目录的默认名是同一个名字去掉 `.tar`。

### 3.3 子命令

```bash
dpull info IMAGE               # 查看镜像详情，不下载
dpull ls [TASK_ID|IMAGE]       # 列出所有任务，或查看一个任务的每一层
dpull resume [TASK_ID|IMAGE]   # 恢复任务；不带参数时等同 dpull ls
dpull rm TASK_ID... | --all    # 删除任务及只有它们在用的缓存
dpull mirrors                  # 列出内置镜像站
dpull config init              # 生成配置文件模板
dpull config show              # 显示当前生效配置
dpull version
```

`ls` 和 `resume` 的参数可以是任务 ID，也可以是镜像名（匹配多个任务时报错并列出 ID）。`resume` 沿用任务记录的平台、输出格式和镜像站；显式传了不同的 `--platform` 会报错。

`dpull ls` 列表列：`TASK ID`、`IMAGE`、`PLATFORM`（多平台显示 `N platforms`）、`FORMAT`、`SIZE`、`LAYERS`（已完成/总数）、`PROGRESS`、`UPDATED`。

#### `dpull info` 输出示例

```
$ dpull info --platform linux/amd64 hello-world:latest
Fetching manifest for hello-world:latest...

Image:      hello-world:latest
Digest:     sha256:d1a8d0a4eeb6...
Platform:  linux/amd64
Available: linux/amd64, linux/arm/v5, linux/arm/v6, linux/arm/v7, linux/arm64/v8, linux/386, ...
Created:    2026-03-23T21:33:59Z

Layers:     1
Total Size: 2.992kB (compressed)
Local disk: /home/me/.dpull/cache  (245.8GiB available, need 512MiB) ✓

Layers:
   1. sha256:4f55086f7dd0...  2.415kB

Largest layers:
   1. sha256:4f55086f7dd0...  2.415kB

Entrypoint: -
WorkingDir: /
```

- `Local disk` 行按默认 docker tar 输出和当前 flag 计算（算上同一任务已经下载的部分），规则见第 8 节。当前目录与缓存不在同一个盘时多一行 `Output disk:`；放不下时行末为 `✗`；低空间模式时行末附说明。
- 写了 `-m` 时末尾多两行 `Testing mirror: ...` / `Mirror configured (test with actual download)`，只是提示，并不探测。
- `info` 只看一个平台，不支持多平台列表。

### 3.4 进度输出

- `bar`（默认）：每层一行 `[i/n] <短 digest>` 进度条，加一行总进度（百分比、已下载/总量、速度、ETA）。
- `plain`：每层完成时打印一行 `[i/n] <digest> complete (<size>)`，并周期性打印 `total xx.x%  已下载 / 总量  速度`。
- `json`：每行一个 JSON 对象，适合 CI：

```json
{"ts":"2026-08-05T10:23:10Z","event":"layer_start","digest":"sha256:9c2e...","index":8,"total":28,"size":6553600000}
{"ts":"2026-08-05T10:23:11Z","event":"layer_progress","digest":"sha256:9c2e...","size":6553600000,"done":5261334528,"percent":80.28}
{"ts":"2026-08-05T10:23:12Z","event":"layer_complete","digest":"sha256:9c2e..."}
```

`layer_progress` 每层最多每 500ms 一条；另有 `overall_progress`（`done`、`size`、`percent`）。`--push` 上传时用同一种 tracker。

- `none`：不显示进度。

---

## 4. 配置文件

路径：`--config` 指定（文件不存在时报错）> `./dpull.yaml` > `~/.dpull/config.yaml`，只读第一个存在的（`cmd/dpull/config.go` 的 `findConfigFile`）。

优先级：命令行 flag > `DPULL_*` 环境变量 > 配置文件 > flag 默认值。环境变量名是 `DPULL_` + 大写键名，`.` 换成 `_`（`DPULL_DOWNLOAD_JOBS`、`DPULL_MIRROR_ENDPOINT`）。

实现：`cmd/dpull/config.go` 里的 `configKeys` 是唯一的键表，每个键对应一个 flag。根命令的 `PersistentPreRunE` 调 `initConfig` → `loadConfig`：用一个新的 viper 实例读文件和环境变量，对命令行没给的 flag（`Changed` 为 false）调用 `flag.Value.Set` 写入。所以全局变量只通过 flag 赋值，且配置来的值不会把 flag 标成 `Changed`，`resume` 判断“用户是否显式传了 `--platform`”时只看命令行。值解析失败时报错并指出键名。`download.min_split_size` 先按 `diskspace.ParseSize` 解析（字节数或 `20M`），`cache_dir` 展开开头的 `~`。

全部键，值为默认值。`dpull config init` 写到 `~/.dpull/config.yaml` 的模板（`configTemplate`）就是这一份，测试保证模板的键与 `configKeys` 完全一致、且加载模板后每个 flag 仍等于默认值：

```yaml
cache_dir: ~/.dpull/cache      # --cache-dir（顶层键）
cache:
  max_size: ""                 # --cache-max-size；空或 "0" 不限制
  keep_after_success: false    # --keep-cache
network:
  proxy: ""                    # --proxy
download:
  jobs: 3                      # -j
  connections: 8               # -x
  min_split_size: 20M          # --min-split-size
  max_retries: 10              # --max-retries
ui:
  progress: bar                # --progress
platform: ""                   # --platform
mirror:
  endpoint: ""                 # -m
  path_template: ""            # --mirror-path
  auto: true                   # --auto-mirror
```

代理优先级：`--proxy` > `DPULL_NETWORK_PROXY` > `network.proxy` > `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY`（都为空时 `registry.Client` 的 Transport 用 `http.ProxyFromEnvironment`）。

新增配置项：在 `configKeys` 和 `configTemplate` 各加一行，flag 本身照常在 `root.go` / `pull.go` 定义。

registry 凭据只从 `$DOCKER_CONFIG/config.json` 或 `~/.docker/config.json` 读取（`auths` 里的 `auth`、`username`/`password`、`identitytoken`）。配了 `credsStore` / `credHelpers` 的 registry 不调用外部助手，打印警告后匿名访问。

mpull 不读配置文件，所有设置都用 flag。

---

## 5. 架构设计

### 5.1 模块划分

```
┌──────────────────────────────────────────────────────────────────┐
│              cmd/dpull                       cmd/mpull           │
│   cobra CLI · flag · 配置 · 编排（pull.go）   模型 CLI            │
└──┬───────┬────────┬─────────┬────────┬────────┬────────┬─────────┘
   │       │        │         │        │        │        │
┌──▼──┐ ┌──▼───┐ ┌──▼─────┐ ┌─▼────┐ ┌─▼────┐ ┌─▼─────┐ ┌▼───────┐
│ ref │ │mirror│ │registry│ │downl │ │store │ │archive│ │ push   │
│     │ │      │ │        │ │oader │ │      │ │docker/│ │        │
│     │ │      │ │        │ │      │ │      │ │oci    │ │        │
└─────┘ └──────┘ └────────┘ └──────┘ └──────┘ └───────┘ └────────┘
      diskspace · progress · auth · taskcli · model（mpull）
```

编排逻辑在 `cmd/dpull/pull.go`、`fetch.go`、`platforms.go`、`push.go`、`diskguard.go`，没有单独的 orchestrator 包。

| 包 | 职责 |
|---|---|
| `internal/ref` | 镜像引用解析、canonical 归一化（补 `docker.io`、`library/`、`:latest`） |
| `internal/mirror` | 内置镜像站列表、地址解析、路径模板渲染 |
| `internal/registry` | Registry V2 API：Bearer token 认证、manifest / index 获取（保留原始字节）、平台选择（含 variant）、blob URL 解析、Range 探测、重定向跟随 |
| `internal/downloader` | 分片规划、多连接、Range 请求、重试、URL 过期刷新、磁盘写满识别 |
| `internal/store` | 内容寻址缓存、`.part` 文件、任务状态持久化、引用计数释放（`ReleaseTask`）、LRU 回收（`Evict`） |
| `internal/diskspace` | 剩余空间（Unix `statfs` / Windows `GetDiskFreeSpaceEx`）、同盘判断、空间预检、缓存上限 |
| `internal/archive` | docker-archive tar 与 OCI layout（目录或 oci-archive）组装 |
| `internal/push` | 用 go-containerregistry 的 `remote` 从缓存推送镜像或 index |
| `internal/progress` | 进度聚合与渲染（bar / plain / json / none） |
| `internal/auth` | 读取 Docker `config.json` 凭据 |
| `internal/taskcli` | dpull 与 mpull 共用的任务表格、任务查找和删除 |
| `internal/model` | mpull：Hugging Face / ModelScope 文件列表、解析、下载与放置 |

### 5.2 主流程（`runPull`）

```
1. 解析 IMAGE
   ref.Parse → Reference{registry, namespace, name, tag, digest}
   解析 --platform / --all-platforms，确定输出格式（多平台强制 oci），校验 --push 目标

2. 任务
   task_id = sha256(IMAGE + 平台键)[:16]，平台键是单个平台、排序后逗号连接的列表或 "all"
   任务已存在：加载并核对缓存（被回收的 blob 标回 pending）
     如果已全部下载且产物需要的 manifest / config 都在缓存 → 跳过下载，直接第 9 步

3. 选来源并获取 manifest（见 2.3）
   GET /v2/{repo}/manifests/{tag}，Accept 同时接受 OCI / Docker 的 index 与 manifest
   index → 按平台选出目标 manifest；跳过 unknown/unknown 的 attestation 条目
   打印 Platform / Available

4. 解析所有平台的 manifest
   原始 manifest 与 index 字节写入缓存（OCI 输出与推送需要，保证 digest 不变）
   已有任务时核对 manifest digest，变了要求 --force

5. 保存任务（tmp → fsync → rename）

6. 磁盘防护（第 8 节）：按 cache.max_size 回收缓存 → 空间预检 → 判定是否低空间模式

7. 下载 config blob，再并发下载所有平台去重后的 layer
   -j 个 blob 并发，每个 blob 内部 -x 个连接分片
   每片完成更新 bitfield 并落盘
   --check-integrity 时逐层校验 sha256；失败或网络错误时这一层换下一个来源

8. （下载结束）

9. 交付
   不是“只推送”时：写 docker-archive tar 或 OCI layout / oci-archive
   --push：从缓存推送
   没有 --keep-cache：ReleaseTask（删除任务和只有它用的 blob）；推送失败时保留缓存
```

---

## 6. 断点续传设计

### 6.1 分片策略

```
blob size < min-split-size (20MiB)，或服务端不支持 Range  →  单连接直下，支持简单 Range 续传
否则                                                    →  分片并发

piece_size = clamp(blob_size / connections, min-split-size, 64MiB)
pieces     = ceil(blob_size / piece_size)
```

例：6.1 GiB 的层，`-x 8` → `6.1GiB / 8` 超过上限，piece_size = 64 MiB，约 98 片，最多 8 个连接同时下载。

piece_size 上限 64MiB，进程被杀时一层最多丢失一片的进度。分片计划（piece_size、pieces）保存在任务里，续传时沿用，改了 `-x` 也不会让已有 bitfield 失效。

### 6.2 状态文件

```
~/.dpull/cache/
├── tasks/
│   └── 3f9a1c0d2b4e5f67.json          # 任务状态，文件名是 task_id
└── blobs/
    └── sha256/
        ├── 9c2e4f1a....part           # 下载中
        └── 3d81b0c7...                # 已完成（去掉 .part）
```

blob 按 digest 存放，多个任务共用。manifest、image index 和 config 也作为 blob 存在这里。分片进度（bitfield）记录在任务 JSON 里，没有单独的位图文件。

任务文件（`internal/store/task.go`，`version: 2`）：

```json
{
  "task_id": "3f9a1c0d2b4e5f67",
  "version": 2,
  "canonical": "docker.io/lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux",
  "platform": "linux/arm64",
  "manifest_digest": "sha256:a3f1c8d2e5b7...",
  "config_digest": "sha256:7b3e9f21...",
  "index_digest": "sha256:0e4d...",
  "images": [
    {
      "platform": "linux/arm64",
      "manifest_digest": "sha256:a3f1c8d2e5b7...",
      "manifest_media_type": "application/vnd.oci.image.manifest.v1+json",
      "config_digest": "sha256:7b3e9f21...",
      "config_size": 7023,
      "layers": ["sha256:9c2e4f1a...", "sha256:3d81b0c7..."]
    }
  ],
  "format": "docker",
  "mirror": {
    "endpoint": "docker.1ms.run",
    "path": "lmsysorg/sglang"
  },
  "created_at": "2026-08-05T10:20:00Z",
  "updated_at": "2026-08-05T10:47:33Z",
  "total_size": 19756941312,
  "blobs": [
    {
      "digest": "sha256:9c2e4f1a...",
      "size": 6553600000,
      "piece_size": 67108864,
      "pieces": 98,
      "bitfield": "ffff...",
      "state": "downloading",
      "verified": false
    },
    {
      "digest": "sha256:3d81b0c7...",
      "size": 3113851904,
      "state": "complete",
      "verified": true
    }
  ]
}
```

- `platform` 是请求的平台：单个平台、排序后逗号连接的列表，或 `all`。
- `images` 每个平台一项；`blobs` 是所有平台 layer 去重后的并集。顶层 `manifest_digest` / `config_digest` 与 `images[0]` 相同，供旧版本读取。
- `format` 是上次的输出格式；`stage` 为 `assembling` 表示正在低空间模式下写 tar。
- mpull 任务的 `platform` 为 `model`，额外有 `output`、`includes`、`excludes`，`blobs` 每个文件一项（带 `path`）。
- `version: 1` 的旧任务加载时原地迁移成只有一个平台的 v2 结构。单平台的任务 ID 算法没变，旧任务可以继续恢复。

**bitfield** 为十六进制字符串，每 bit 对应一个 piece，`1` 表示已完成。

写入策略：每完成一片 → 更新 bitfield → 写临时文件 → `fsync` → `rename` 原子替换。写入串行化，避免并发分片写出过期的 bitfield。

### 6.3 恢复逻辑

```
dpull resume 3f9a1c0d2b4e5f67
或
重新执行相同的 dpull 命令（task_id 相同，自动续传）
```

恢复时：

1. 读取状态文件，把记录为完成但缓存里已经没有文件的 blob 标回 pending
2. 校验 manifest digest 是否仍然一致（tag 可能被重新推送）—— 不一致则提示并要求 `--force`
3. 对每个 blob：
   - `state == complete && verified` → 跳过
   - 有 `.part` + bitfield → 只下载 bitfield 为 0 的片
   - 无记录 → 全新下载
4. **重新获取 blob 的下载 URL**（见 6.4）

### 6.4 预签名 URL 过期（关键坑）

Registry 的 blob 端点通常返回 `307` 重定向到对象存储的**带签名 URL**：

```
GET /v2/lmsysorg/sglang/blobs/sha256:9c2e...
→ 307 Location: https://xxx.oss-cn-hangzhou.aliyuncs.com/docker/registry/v2/blobs/...
                ?Expires=1754387234&Signature=xxx
```

签名有效期通常 **5–15 分钟**。这意味着：

- ❌ **不能**把重定向后的 URL 存进状态文件供下次复用 → 恢复时必然 403
- ❌ **不能**在一次长时间下载中始终使用同一个 URL → 下载 6GB 层耗时超过有效期后中途 403
- ✅ **必须**：每个分片连接建立前，或检测到 403/401 时，重新请求 `/v2/{repo}/blobs/{digest}` 获取新的重定向地址
- ✅ 解析时用带 `Range: bytes=0-0` 的 `GET`，**不能用 `HEAD`**：Docker Hub、quay.io 对 `HEAD` 回 `200`、对 `GET` 才回 `307/302`；public.ecr.aws 对 blob 的 `HEAD` 直接回 `401`
- ✅ 下载分片时若仍遇到重定向则跟随（`Range` 头保留），但跳到其他主机时去掉 registry 的 `Authorization` 头

实现要点：

```go
// 伪代码
type BlobURLResolver struct {
    mu       sync.Mutex
    cached   string
    expireAt time.Time
}

func (r *BlobURLResolver) Get(ctx context.Context) (string, error) {
    r.mu.Lock()
    defer r.mu.Unlock()
    // 保守起见提前 60s 视为过期
    if time.Now().Before(r.expireAt.Add(-60 * time.Second)) {
        return r.cached, nil
    }
    // 重新走 /v2/ 端点拿 307，禁止自动跟随重定向
    loc, exp := r.resolve(ctx)
    r.cached, r.expireAt = loc, exp
    return loc, nil
}
```

有效期从 URL 的 `Expires` 参数解析；解析不到则默认 5 分钟。

**这是自己实现相比直接用 aria2c 拉 blob 的最大优势** —— aria2c 无法感知 registry 语义，中断恢复时用旧 URL 必然失败。

### 6.5 Range 支持探测

并非所有 registry / CDN 都支持 Range 请求：

```
GET <解析出的 blob 地址>  Range: bytes=0-0
→ 206 Partial Content   → 可分片
→ 200                   → 退化为单连接（立即断开，不下载整层）
```

退化模式仍支持简单续传：`Range: bytes={已下载字节数}-`，若服务端返回 `200` 而非 `206`，说明不支持，只能从零开始。

---

## 7. 输出格式

### 7.1 docker-archive（默认）

tar 包结构（`internal/archive/docker.go`）：

```
manifest.json
<config-digest-hex>.json
<layer1-digest-hex>.tar.gz
<layer2-digest-hex>.tar.gz
...
```

layer 直接放 registry 返回的压缩 blob，`docker load` 会自己解压。

**`manifest.json` 是让 `docker load` 显示正确名称的关键**：

```json
[
  {
    "Config": "7b3e9f21....json",
    "RepoTags": [
      "lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux"
    ],
    "Layers": [
      "9c2e4f1a....tar.gz",
      "3d81b0c7....tar.gz"
    ]
  }
]
```

**RepoTags 归一化规则**（`normalizeRepoTag`，作用于命令行写的 IMAGE 或 `--name`）：

| 输入 | RepoTags 写入 |
|---|---|
| `docker.io/lmsysorg/sglang:v1` | `lmsysorg/sglang:v1`（去掉 `docker.io/`） |
| `docker.io/library/nginx:1.27` | `nginx:1.27`（去掉 `docker.io/library/`） |
| `nginx:1.27` | `nginx:1.27`（原样） |
| `ghcr.io/foo/bar:v1` | `ghcr.io/foo/bar:v1`（保留） |
| 按 digest 引用、没有 tag | 不写 RepoTags（`docker load` 不接受带 digest 的 RepoTag） |

> **注意 layer 顺序**：`Layers` 数组必须与 manifest 中的顺序严格一致，且与 config 的 `rootfs.diff_ids` 对应。

docker-archive 只能放一个平台；多平台下载会自动切换为 OCI 并打印提示。

### 7.2 OCI Layout（`--format oci`）

`internal/archive/oci.go`。`-o` 以 `.tar` 结尾（不分大小写）写成 oci-archive tar，否则写成目录：

```
<output>/
├── oci-layout                    {"imageLayoutVersion":"1.0.0"}
├── index.json
└── blobs/sha256/...
```

- manifest 从缓存原样写入，manifest digest 不变。
- 写目录时 blob 优先硬链接自缓存，失败再复制，所以与缓存同盘时不额外占空间，之后释放缓存也不影响输出。
- `index.json` 只有一项，带两个注解：`org.opencontainers.image.ref.name` 为 tag（skopeo 的 `oci:DIR:TAG` 用它），`io.containerd.image.name` 为完整镜像名（如 `docker.io/library/nginx:1.27`，或 `--name` 的值；`ctr import` 和 docker 25+ 用它）。

单平台时 `index.json` 直接指向 manifest，并带上从 config 读出的 platform：

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.index.v1+json",
  "manifests": [
    {
      "mediaType": "application/vnd.oci.image.manifest.v1+json",
      "digest": "sha256:a3f1c8d2...",
      "size": 4721,
      "platform": {"architecture": "arm64", "os": "linux", "variant": "v8"},
      "annotations": {
        "io.containerd.image.name": "docker.io/lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux",
        "org.opencontainers.image.ref.name": "v0.5.15.post1-cu130-runtime-linux"
      }
    }
  ]
}
```

多平台时 `index.json` 指向一个嵌套的 image index（也写进 `blobs/`），它列出下载的各个平台。源 index 的每一项都下载了时沿用源 index 的原始字节，digest 不变；否则（只选了部分平台，或源 index 含 attestation 条目）用源条目原样重新编码一个只含已下载平台的 index，并打印提示。

产物可用 `skopeo inspect --raw oci:<dir>`、`skopeo copy oci:<dir>:<tag> docker://...`、`ctr images import` 消费。写完后 dpull 会打印对应的 `skopeo inspect` 命令。

### 7.3 推送（`--push`）

`cmd/dpull/push.go` 与 `internal/push`：

- 先照常下载到缓存（复用断点续传），再从缓存推送。只写 `--push` 不写 `-o` 时不生成本地产物，空间预检也不算产物。
- 目标没写 tag 时沿用源镜像的 tag；目标写 digest 会报错（digest 由源决定）。源按 digest 引用时目标必须写 tag。
- 缓存包装成 go-containerregistry 的 `v1.Image`，manifest 用原始字节，单平台用 `remote.Write`，多平台用 `remote.WriteIndex` 推送 7.2 中同样的 index。所以单平台推送后的 digest 与源一致；多平台的 index digest 规则同 7.2，每个平台的 manifest digest 不变。
- `remote` 处理 Bearer 认证，并先 HEAD 检查，目标已有的层直接跳过，推送中断后重跑只上传缺少的层；也会尝试跨仓库 mount。
- 传输层复用 `registry.Client` 的 Transport（代理、`--push-insecure` 的 TLS 设置），凭据来自 Docker `config.json`，并发数用 `-j`，进度接入同一个 tracker。
- 完成后打印 `Pushed: <tag>@<digest>` 和 `Layers: N uploaded, M already on target[, K mounted]`，并说明 digest 是否与源一致。
- TLS 证书错误时提示加 `--push-insecure`，对 HTTPS 请求回了 HTTP 时提示加 `--push-plain-http`。
- 推送失败时保留缓存，重跑不用重新下载。

---

## 8. 磁盘空间与缓存管理

### 8.1 空间预检

拿到 manifest 之后、下载 blob 之前（`cmd/dpull/diskguard.go`，计算在 `internal/diskspace/plan.go`）：

- 缓存盘需要：还没下载的字节数（总量减去已下载）。
- 产物需要（`diskspace.Output`）：
  - docker tar、oci-archive：完整一份（`OutputCopy`）
  - OCI 目录：与缓存同盘时 0，否则完整一份（`OutputLink`）
  - 只推送：0（`OutputNone`）
- 每个盘的需求再加余量 `max(5%, 512MB)`。
- 缓存和输出同盘时合起来检查一次，不同盘时分别检查。
- 放不下时报 `not enough disk space on <path>: need X, Y available`，并附建议：`--cache-dir`、`-o`、`dpull rm`、（开了 `--keep-cache` 时）`--keep-cache=false`、`--no-space-check`。
- 测不出剩余空间时只打印警告，继续下载。
- `--no-space-check` 跳过预检（缓存上限的回收仍然执行）。

### 8.2 低空间模式

条件：输出 docker tar、缓存与 tar 同盘、没有 `--keep-cache`，放不下“剩余下载 + 完整 tar”，但放得下“剩余下载 + 最大的一层”（再加余量）。

这时打印警告，写 tar 时每写完某个 blob 的最后一次引用就删除它（其他任务也引用的 blob 不删），并把它在任务里标回 pending，任务 `stage` 置为 `assembling`。组装中途失败时，重跑会重新下载已删除的层。

带 `--push`（推送需要写完 tar 之后的缓存）或输出 oci-archive 时，同样的情况直接报错并给出建议（去掉 `-o` 只推送、写 OCI 目录、`--cache-dir`、`--no-space-check`）。

### 8.3 磁盘写满

下载写盘（`internal/downloader/piece.go`）和写 tar / OCI 产物时，遇到 ENOSPC、EDQUOT（Windows 上是 `ERROR_DISK_FULL` / `ERROR_HANDLE_DISK_FULL`）报 `disk full while writing <path>`，提示腾出空间后重跑同一条命令；分片进度已经落盘，可以继续。

### 8.4 缓存上限与回收

- `--cache-max-size` 或 `cache.max_size`（`100G`、`512MiB` 等，1024 进制）。空或 `0` 不限制。
- 下载前如果“缓存已用 + 本次剩余下载 > 上限”，调用 `Store.Evict` 按 mtime 从旧到新删除，直到腾出差额。未完成或 `assembling` 的任务、以及本次任务引用的 blob 不会被删；已完成任务的 blob 被删后，该任务里对应的层标回 pending。
- 回收后仍超限就报错，建议 `dpull rm` 或调大上限。

### 8.5 引用计数释放

`Store.ReleaseTask` 删除任务文件，以及没有其他任务引用的 blob（含 `.part`）。用在两处：

- 交付成功后的清理（没有 `--keep-cache` 时）
- `dpull rm` / `mpull rm`

所以多个镜像共用的基础层、同一模型不同 include 共用的文件不会被误删。

---

## 9. mpull

`cmd/mpull` 与 `internal/model`，下载引擎、store、diskspace、taskcli 与 dpull 共用。

- 仓库：`org/name` / `hf:org/name` 为 Hugging Face，默认 `main` 分支；`ms:org/name` 为 ModelScope，默认 `master`。也接受仓库页面 URL。
- 来源：`-m hf-mirror|huggingface|modelscope`。不写 `-m` 时，没有代理走 `hf-mirror.com`，有代理走 `huggingface.co`；连不上，或者镜像站把请求转回官方时，换另一个 Hugging Face 域名再试一次。
- 解析文件下载地址时跟随同一个 hub 主机上的重定向（最多 5 次），例如 huggingface.co 把小的非 LFS 文件 307 到自己的 `/api/resolve-cache/...`；重定向到另一个 hub（如 hf-mirror.com → huggingface.co）视为失败。
- token：`--token`，或 `HF_TOKEN` / `~/.cache/huggingface/token`，ModelScope 读 `MODELSCOPE_API_TOKEN` / `~/.modelscope/credentials`。
- `--include` / `--exclude` 可重复，按 glob 过滤文件。
- 缓存在 `~/.mpull/cache`，文件校验后硬链接到输出目录（默认 `./<模型名>`），硬链接失败时复制。下载完成后保留缓存和任务。
- 下载前同样做空间预检（输出按 `OutputLink` 计算）和缓存上限回收，`--no-space-check`、`--cache-max-size` 只能用 flag 传入，mpull 不读配置文件。
- 子命令：
  - `mpull info MODEL`：列出文件和体积，不下载
  - `mpull mirrors`：列出三个来源
  - `mpull ls [TASK_ID|MODEL]`：列表列为 `TASK ID`、`MODEL`（`org/name@revision`）、`SIZE`、`FILES`、`PROGRESS`、`OUTPUT`、`UPDATED`；详情显示来源、输出目录、include / exclude 和每个文件的状态。参数可以是任务 ID、`org/name@revision` 或 `org/name`
  - `mpull rm TASK_ID... | --all`：只删除模型任务及只有它们在用的缓存文件，不动输出目录里的文件
- 任务记录 `output`、`includes`、`excludes` 供 `ls` 展示，旧任务显示 `-`。

---

## 10. 项目结构

```
dpull/
├── cmd/
│   ├── dpull/
│   │   ├── main.go
│   │   ├── root.go               # 根命令、全局 flag
│   │   ├── pull.go               # 默认命令：下载、组装、交付
│   │   ├── fetch.go              # 来源选择与镜像站探测
│   │   ├── platforms.go          # 平台选择、格式切换、多平台 index
│   │   ├── push.go               # --push
│   │   ├── diskguard.go          # 空间预检、低空间模式、缓存上限
│   │   ├── info.go
│   │   ├── ls.go
│   │   ├── resume.go
│   │   ├── rm.go
│   │   ├── mirrors.go
│   │   ├── config.go             # 配置键表、读取与优先级、config init|show
│   │   └── version.go
│   └── mpull/
│       ├── main.go
│       ├── root.go
│       ├── pull.go
│       ├── tasks.go              # ls / rm
│       └── token.go
├── internal/
│   ├── archive/                  # docker.go、oci.go
│   ├── auth/                     # keychain.go：Docker config.json
│   ├── diskspace/                # 剩余空间、预检计划、缓存上限
│   ├── downloader/               # 调度、分片、重试
│   ├── mirror/                   # 内置镜像站、模板
│   ├── model/                    # mpull 的 hub 解析与下载
│   ├── progress/                 # bar / plain / json
│   ├── push/                     # 推送
│   ├── ref/                      # 引用解析
│   ├── registry/                 # Registry V2 客户端
│   ├── store/                    # 缓存与任务状态
│   └── taskcli/                  # 共用的 ls / rm
├── pkg/version/                  # ldflags 注入的版本信息
├── .github/workflows/release.yml
├── Makefile
├── go.mod
├── LICENSE
├── README.md
└── dpull-开发文档.md
```

## 11. 依赖

| 用途 | 库 | 说明 |
|---|---|---|
| CLI | `github.com/spf13/cobra` | 子命令、flag |
| 配置 | `github.com/spf13/viper` | YAML + 环境变量 |
| Registry 协议与推送 | `github.com/google/go-containerregistry` | 引用解析、认证类型；推送用 `pkg/v1/remote`。下载环节自己实现 |
| 进度条 | `github.com/vbauerster/mpb/v8` | 多进度条渲染 |
| 重试 | `github.com/cenkalti/backoff/v4` | 指数退避（1s 起，最长 30s） |
| 单位解析 | `github.com/docker/go-units` | `100G` → 字节、大小显示 |
| 系统调用 | `golang.org/x/sys` | `statfs` / `GetDiskFreeSpaceEx`、磁盘写满识别 |

**关于 go-containerregistry**：借用它的引用解析、认证链、类型定义和推送，可以省掉大量协议细节，但 `remote.Image()` 的下载路径是流式无断点的，下载必须自己实现。这是 dpull 的核心价值所在。

---

## 12. 构建与发布

### 12.1 Makefile

| 目标 | 作用 |
|---|---|
| `make build` | 构建 `bin/dpull` 和 `bin/mpull`（`CGO_ENABLED=0`、`-trimpath`，ldflags 注入 Version / Commit / BuildDate） |
| `make install` | `go install` 两个命令 |
| `make test` / `make test-verbose` | `go test ./...` |
| `make lint` | `golangci-lint run ./...` |
| `make release` | 本地交叉编译 5 个平台并打包到 `dist/` |
| `make clean` | 删除 `bin/`、`dist/` |

### 12.2 `.github/workflows/release.yml`

推送 `v*` tag（或手动触发并填写 tag）时运行：

- 矩阵构建 linux/amd64、linux/arm64、darwin/amd64、darwin/arm64、windows/amd64，Go 版本取自 `go.mod`。
- 每个平台一个压缩包 `dpull_<tag>_<os>_<arch>.tar.gz`（Windows 为 `.zip`），同时包含 `dpull`、`mpull`、`README.md`、`LICENSE`。
- 用 `softprops/action-gh-release` 创建 Release，自动生成 release notes。

仓库目前没有 CI 工作流和 goreleaser 配置。

```bash
git tag -a v0.1.0 -m "release"
git push origin v0.1.0
```

---

## 13. 跨平台注意事项

| 问题 | 处理 |
|---|---|
| 路径分隔符 | 一律用 `filepath.Join` |
| 缓存目录 | 固定为 `~/.dpull/cache`（mpull 为 `~/.mpull/cache`），可用 `--cache-dir` 改 |
| 原子写入 | 写临时文件后 `os.Rename` 替换 |
| 剩余空间 | Unix 用 `statfs`，Windows 用 `GetDiskFreeSpaceEx`，分 build tag 实现 |
| 磁盘写满 | Unix 识别 `ENOSPC` / `EDQUOT`，Windows 识别 `ERROR_DISK_FULL` / `ERROR_HANDLE_DISK_FULL` |
| 大文件 | 大小与偏移统一用 `int64` |
| 文件名 | 自动命名时把 tag 中的 `:` 替换为 `_` |
| 默认平台 | 宿主机 `GOOS/GOARCH`；Mac 上拉 Linux 镜像要写 `--platform linux/amd64` 或 `linux/arm64` |
| CGO | 全部 `CGO_ENABLED=0`，保证静态链接 |

---

## 14. 测试

`go test ./...` 覆盖：

- `ref`：引用解析（`library/` 补全、digest、端口号）
- `mirror`：模板渲染、地址解析
- `registry`：平台匹配（含 variant）、index 子集、blob URL 解析与重定向（用 httptest 模拟 Docker Hub、quay.io、public.ecr.aws 的行为）
- `downloader`：分片计划、续传、416 处理、跨主机重定向去掉 `Authorization`
- `store`：bitfield、任务 v1 → v2 迁移、`ReleaseTask` 引用计数、`Evict`
- `diskspace`：同盘 / 跨盘 / OCI 硬链接 / 只推送的预检计算、低空间模式、写满识别
- `archive`：RepoTags 归一化、OCI layout 结构与 manifest digest 不变
- `model`：hub 解析、同主机重定向、跨 hub 重定向拒绝
- 集成测试（`cmd/dpull/oci_integration_test.go`、`push_integration_test.go`、`internal/push/push_registry_test.go`）：用 `go-containerregistry/pkg/registry` 起内存 registry，覆盖多平台拉取后输出 OCI、`--push` 推送并核对 digest、推送中断后重跑跳过已有层。不需要外部服务。

### 手工验收

```bash
dpull --platform linux/amd64 hello-world:latest
docker load -i hello-world_latest.tar

dpull --format oci --all-platforms nginx:1.27
skopeo inspect --raw oci:nginx_1.27

dpull --platform linux/arm64 -x 8 -j 3 -m docker.1ms.run \
      docker.io/lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux
# 中途 Ctrl-C 若干次，重跑同一命令，确认从断点恢复
# 完成后 docker load，确认显示 lmsysorg/sglang:v0.5.15.post1-cu130-runtime-linux

# 用一个很小的 --cache-dir 分区触发空间不足的报错
```

---

## 15. 实现状态

已实现：

- [x] 引用解析与 canonical 归一化
- [x] Registry V2 协议：Bearer 认证、manifest / index 获取、平台选择（含 variant）
- [x] 镜像站：`-m` 地址与前缀、`--mirror-path` 模板、内置镜像站、docker.io 不可达时自动切换、逐层切换来源
- [x] 分片并发下载（`-x` / `-j`）、bitfield 字节级断点
- [x] 预签名 URL 自动刷新、跟随 registry 到对象存储的重定向
- [x] sha256 校验
- [x] docker-archive 输出（RepoTags 正确）、`--name`
- [x] OCI layout（目录 / oci-archive）、多平台、`--all-platforms`
- [x] `--push` 推送到私有 registry（digest 不变、已有层跳过）
- [x] 磁盘空间预检、低空间模式、写满提示、`cache.max_size` LRU 回收、引用计数清理
- [x] `info` / `ls` / `resume` / `rm` / `mirrors` / `config init|show` / `version`
- [x] 代理（flag / 配置 / 环境变量）
- [x] 配置文件：所有键都生效，优先级 flag > `DPULL_*` 环境变量 > 配置文件 > 默认值
- [x] 进度显示 bar / plain / json / none
- [x] mpull：Hugging Face / HF-Mirror / ModelScope，`info` / `mirrors` / `ls` / `rm`
- [x] GitHub Actions 打 tag 发布

未实现：

- [ ] 凭据助手（`credsStore` / `credHelpers`）
- [ ] 限速
- [ ] CI 工作流（每次提交跑测试）

---

## 16. 风险与权衡

| 风险 | 影响 | 缓解 |
|---|---|---|
| 加速站不稳定 / 关停 | 下载失败 | 内置多个镜像站自动切换，逐层切换来源；`-m` 可写任意地址 |
| 预签名 URL 与重定向机制各家不同 | 续传失败 | 解析用 ranged GET，URL 按过期时间刷新，401/403 时重新解析 |
| 高并发被 registry 限流 | 429 | 默认 `-x 8 -j 3` 保守值；429 按指数退避重试 |
| 大镜像磁盘占用翻倍 | 磁盘写满 | 下载前空间预检；低空间模式边写 tar 边删缓存；`--push` 不写 `-o` 时不生成 tar |
| Docker Hub 匿名拉取限额 | 401/429 | 读取 `~/.docker/config.json` 的凭据；镜像站通常已绕过此限制 |
| manifest 在下载期间被覆盖 | 数据不一致 | 状态文件记录 manifest digest，恢复时比对，不一致要求 `--force` |

---

## 17. 附：与现有工具的关系

dpull 不重复造轮子，而是补齐现有工具在**弱网大镜像**场景下的空白：

- **协议层**复用 go-containerregistry，与 crane 生态兼容
- **下载层**自研，这是 crane / skopeo 都缺失的部分
- **产物**为标准 docker-archive / OCI Layout，可被 docker、containerd、skopeo、crane 直接消费，也可以直接推送到私有 registry

定位：`aria2c` 之于 `wget`，`dpull` 之于 `crane`。
