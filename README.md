# dpull

Docker 镜像下载工具，支持多连接下载、字节级断点续传、镜像源重写和代理配置。

同仓库的 `mpull` 用同一套下载引擎拉取模型仓库。Hugging Face 和 HF-Mirror 共用协议，只换域名；ModelScope 是另一家仓库，用 `ms:org/name`。

## 特性

- **字节级断点续传**：支持任意时刻中断和恢复，不会重复下载已完成的部分
- **多连接下载**：每个 blob 可使用多个并发连接，充分利用带宽
- **并发下载层**：支持同时下载多个镜像层
- **镜像源重写**：支持国内镜像源，加速下载
- **代理支持**：支持 HTTP/HTTPS 代理，优先级：`--proxy` > 配置文件 > 环境变量
- **完整性校验**：下载后自动验证 sha256 摘要
- **Docker 兼容**：生成标准 docker-archive tar 文件，可直接 `docker load`
- **OCI 与多平台**：`--format oci` 输出 OCI layout 目录或 oci-archive tar；`--platform` 可写多个平台，`--all-platforms` 下载全部平台
- **推送到私有仓库**：`--push` 把下载好的镜像推到 Harbor 等 registry，manifest 原样推送，digest 不变
- **磁盘防护**：下载前检查剩余空间；空间紧张时边写 tar 边删缓存；`cache.max_size` 按最近最少使用回收缓存
- **身份验证**：兼容 `~/.docker/config.json` 凭据

## 安装

### 从源码构建

```bash
git clone https://github.com/wjzhangq/dpull.git
cd dpull
make build
# bin/dpull  下载 Docker 镜像
# bin/mpull  下载模型仓库
```

### 使用 go install

```bash
go install github.com/wjzhangq/dpull/cmd/dpull@latest
go install github.com/wjzhangq/dpull/cmd/mpull@latest
```

### 下载预编译二进制

从 [Releases](https://github.com/wjzhangq/dpull/releases) 下载对应平台的压缩包。每个包同时包含 `dpull` 和 `mpull`（Windows 为 `.zip`，里面是 `.exe`）。

```text
dpull_v1.0.5_darwin_arm64.tar.gz
# 解压后：dpull、mpull、README.md、LICENSE
```

## 快速开始

### 验证安装

`hello-world:latest` 只有一层、体积很小，用来确认网络和 `docker load` 是否正常。官方镜像是 Linux，Mac 上请带上 `--platform linux/amd64`。

```bash
dpull --platform linux/amd64 hello-world:latest
docker load -i hello-world_latest.tar
docker run --rm hello-world
```

`docker.io` 连不上时会自动试内置镜像站。也可以指定一个站：

```bash
dpull -m 1ms --platform linux/amd64 hello-world:latest
```

### 基本用法

```bash
# 下载镜像
dpull nginx:1.27

# 使用代理
dpull --proxy http://127.0.0.1:7890 nginx:1.27

# 使用镜像源。仓库路径会自动接在地址后面
dpull -m docker.1ms.run nginx:1.27

# 导入后的镜像名改成别的
dpull -m docker.1ms.run --name mynginx:1.27 nginx:1.27

# 多连接下载（每个 blob 16 个连接，同时下载 5 个 blob）
dpull -x 16 -j 5 docker.io/lmsysorg/sglang:v0.5.15

# 指定平台。默认输出 nginx_1.27_arm64.tar
dpull --platform linux/arm64 nginx:1.27

# 加载到 Docker
docker load -i nginx_1.27.tar
```

默认输出文件名是 `<name>_<tag>.tar`。平台不是 `linux/amd64` 且写成 `os/arch` 时，再加 `_<arch>` 后缀。`-o` 指定其它路径。

### 断点续传

```bash
# 启动下载
dpull docker.io/lmsysorg/sglang:v0.5.15

# 中断后（Ctrl-C 或网络故障），继续下载
dpull docker.io/lmsysorg/sglang:v0.5.15

# 或者使用 --continue 标志
dpull --continue docker.io/lmsysorg/sglang:v0.5.15
```

### 任务管理

```bash
# 列出所有任务：任务 ID、镜像、平台、输出格式、大小、已完成层数、进度、更新时间
dpull ls

# 查看一个任务的每一层。参数可以是任务 ID，也可以是镜像名
dpull ls <task-id>

# 恢复指定任务，沿用任务记录的平台、输出格式和镜像站。不带参数时等同 dpull ls
dpull resume <task-id>

# 删除任务和缓存
dpull rm <task-id>

# 删除所有任务
dpull rm --all
```

任务 ID 由镜像名和平台计算得出，所以重跑同一条命令会接着上次的任务。下载完成、产物写好或推送成功后，任务和缓存会被清理，除非加了 `--keep-cache`。`dpull rm` 只删除没有其他任务在用的 blob，共用的基础层会留在缓存里。

### 查看镜像信息

```bash
# 查看镜像详情（不下载）
dpull info nginx:1.27
```

输出包括 digest、平台、创建时间、层数和压缩后的总大小、每一层、最大的 3 层，以及 config 里的 `Entrypoint` 和 `WorkingDir`。还有一行磁盘状态，按默认的 docker tar 输出计算，算上已经下载的部分；当前目录（默认输出位置）和缓存不在同一个盘时多一行 `Output disk:`，放不下时行末是 `✗`：

```text
Local disk: /home/me/.dpull/cache  (245.8GiB available, need 512MiB) ✓
```

## 输出格式与多平台

`--format` 默认 `docker`，生成可以 `docker load` 的 docker-archive tar。`--format oci` 生成 OCI image layout：

- `-o` 以 `.tar` 结尾时写成 oci-archive tar，否则写成目录。默认是去掉 `.tar` 的默认文件名，例如 `nginx_1.27/`。
- 目录和缓存在同一个文件系统时，blob 用硬链接放进去，不额外占空间。
- manifest 原样写入，digest 不变。`index.json` 带 `org.opencontainers.image.ref.name`（tag）和 `io.containerd.image.name`（完整镜像名，或 `--name` 的值）两个注解。

```bash
# OCI layout 目录，可以用 skopeo、crane、ctr 读取
dpull --format oci nginx:1.27
skopeo inspect --raw oci:nginx_1.27

# 两个平台写进一个 oci-archive tar
dpull --platform linux/amd64,linux/arm64 -o nginx.tar nginx:1.27

# 全部平台
dpull --all-platforms nginx:1.27
```

`--platform` 写成 `os/arch` 或 `os/arch/variant`，多个平台用逗号分隔。不写时用本机平台。docker-archive 只能放一个平台，所以选了多个平台或 `--all-platforms` 时会自动切换为 `--format oci` 并打印提示。

多平台时，`index.json` 指向一个 image index。源 index 的每一项都下载了时，沿用源 index 的原始字节。否则生成只列出已下载平台的新 index 并打印提示，它的 digest 与源 index 不同，每个平台的 manifest digest 不变。attestation 条目（`unknown/unknown`）不会下载，所以带 attestation 的镜像即使用 `--all-platforms` 也会生成新 index。

## 推送到私有仓库

`--push` 先把镜像下载到缓存（同样支持断点续传），再从缓存推送到目标 registry。

```bash
# 只推送，不生成 tar
dpull --push harbor.local/proj/nginx:1.27 nginx:1.27

# 自签证书
dpull --push harbor.local/proj/nginx:1.27 --push-insecure nginx:1.27

# 没有 TLS 的 registry
dpull --push 192.168.1.10:5000/nginx:1.27 --push-plain-http nginx:1.27

# 既输出文件也推送
dpull --push harbor.local/proj/nginx:1.27 -o nginx.tar nginx:1.27
```

- 目标没写 tag 时沿用源镜像的 tag。目标不能写 digest。
- manifest 原样推送，推送完成后打印目标 digest。单平台时与源镜像一致。多平台时推送的 index 规则同上：源 index 每一项都下载了才与源 digest 一致，否则 index digest 会变，每个平台的 manifest digest 不变。
- 目标上已经存在的层直接跳过，推送中断后重跑只上传缺少的层。
- 凭据从 `~/.docker/config.json` 读取，和下载时一样。
- 推送失败时保留缓存，重跑不需要重新下载。

## 磁盘空间

拿到 manifest 之后、开始下载之前，dpull 会检查剩余空间：

- 缓存所在的盘需要放下还没下载的部分。产物需要的空间按输出方式算：docker tar 和 oci-archive 是完整一份；OCI 目录与缓存同盘时为 0，不同盘时是完整一份；只 `--push` 时为 0。
- 每个盘再留 5% 的余量，至少 512 MB。
- 缓存和输出不在同一个盘时，分别检查。
- 空间不够时报错，写明需要多少、可用多少，并给出建议（`--cache-dir`、`-o`、`dpull rm`、`--no-space-check`）。
- `--no-space-check` 跳过这个检查。

**低空间模式**：输出 docker tar、缓存和 tar 在同一个盘、没有 `--keep-cache` 也没有 `--push` 时，如果放不下“缓存 + 完整 tar”，但放得下“缓存 + 最大的一层”，dpull 会打印警告，每写完一层就从缓存删掉这一层。组装中途失败时，已删除的层会在重跑时重新下载。oci-archive 和带 `--push` 的下载不走这个模式，会直接报错并给出建议。

下载或写产物时磁盘写满，会报 `disk full` 并保留断点，腾出空间后重跑同一条命令即可继续。

**缓存上限**：`--cache-max-size` 或配置文件里的 `cache.max_size`（如 `100G`）设置缓存上限，不设或为 `0` 时不限制。下载前如果“缓存已用 + 本次还要下载的”超过上限，按修改时间回收最久没用的 blob。未完成任务和本次任务用到的 blob 不会被回收；已完成任务的层被回收后，下次运行会重新下载。回收后仍然超限就报错。

`dpull info` 会显示这次下载在本机是否放得下（见上文“查看镜像信息”）。

## 模型下载（mpull）

`mpull` 下载 Hugging Face、HF-Mirror 和 ModelScope 上的模型文件，断点续传和多连接与 `dpull` 相同。仓库 ID 写成 `org/name`。

不写镜像站、也没配代理时，Hugging Face 仓库走 `hf-mirror.com`。配了代理，或者 `-m huggingface`，走官方。连不上，或者镜像站只是把请求转回官方，会换另一个 Hugging Face 域名再试一次。ModelScope 是另一家仓库，用 `ms:` 前缀，不能靠 `-m` 把 Hugging Face 的 ID 改写成它的 ID。

| 写法 | 仓库 | 默认分支 |
|---|---|---|
| `org/name`、`hf:org/name` | Hugging Face | `main` |
| `-m huggingface org/name` | huggingface.co | `main` |
| `ms:org/name` | modelscope.cn | `master` |

```bash
# 默认 HF-Mirror
mpull Qwen/Qwen2.5-7B-Instruct

# 官方 Hub。门禁模型需要 token，也读 HF_TOKEN 和 ~/.cache/huggingface/token
mpull -m huggingface --token "$HF_TOKEN" meta-llama/Llama-3.1-8B-Instruct

# ModelScope。token 读 MODELSCOPE_API_TOKEN 和 ~/.modelscope/credentials
mpull ms:Qwen/Qwen2.5-7B-Instruct

# 先看文件和体积
mpull info Qwen/Qwen2.5-7B-Instruct

# 只要权重和配置。-x / -j / --proxy 与 dpull 相同
mpull -x 16 -j 3 -o ./models/qwen \
  --include '*.safetensors' --include '*.json' \
  Qwen/Qwen2.5-7B-Instruct
```

文件先进入 `~/.mpull/cache`，校验通过后硬链接到输出目录（默认 `./<模型名>`）。中断后重跑同一条命令会从分片继续。也可以直接粘贴仓库页面地址，例如 `https://huggingface.co/Qwen/Qwen2.5-7B-Instruct/tree/main`。

下载前同样检查剩余空间：输出目录和缓存同盘时只算缓存需要的空间，不同盘时输出目录还要放下一份。`--no-space-check` 跳过检查，`--cache-max-size` 设置缓存上限，规则与 dpull 相同。mpull 不读 dpull 的配置文件，这些设置只能用 flag 传入。

mpull 的任务管理：

```bash
# 列出模型任务：任务 ID、模型@revision、大小、已完成文件数、进度、输出目录、更新时间
mpull ls

# 查看一个任务的每个文件，以及输出目录和 --include / --exclude。
# 参数可以是任务 ID、org/name@revision 或 org/name
mpull ls Qwen/Qwen2.5-7B-Instruct

# 删除任务，以及只有这些任务在用的缓存文件
mpull rm <task-id>
mpull rm --all
```

与 dpull 不同，mpull 下载完成后保留缓存和任务，需要时用 `mpull rm` 清理。`mpull rm` 不会动已经放到输出目录里的文件。旧版本创建的任务没有记录输出目录和过滤条件，`ls` 里显示 `-`。

## 配置文件

dpull 按顺序查找配置文件：`--config` 指定的文件（不存在时报错），当前目录的 `dpull.yaml`，`~/.dpull/config.yaml`。只读第一个找到的。

优先级（从高到低）：命令行 flag > `DPULL_*` 环境变量 > 配置文件 > 默认值。环境变量名是 `DPULL_` 加上大写的键名，`.` 换成 `_`，如 `DPULL_DOWNLOAD_JOBS=5`、`DPULL_PLATFORM=linux/arm64`、`DPULL_MIRROR_ENDPOINT=docker.1ms.run`。

读取的配置项就是下面这些，值都是默认值。`dpull config init` 在 `~/.dpull/config.yaml` 写的就是这份模板（已存在时报错），生成后不改任何值时行为和没有配置文件一样：

```yaml
cache_dir: ~/.dpull/cache      # 缓存目录，对应 --cache-dir。注意是顶层的 cache_dir；~ 会展开
cache:
  max_size: ""                 # 缓存上限，对应 --cache-max-size，如 "100G"。空或 "0" 表示不限制
  keep_after_success: false    # 完成后保留缓存，对应 --keep-cache
network:
  proxy: ""                    # HTTP 代理，对应 --proxy。空时用环境变量 HTTP_PROXY / HTTPS_PROXY
download:
  jobs: 3                      # 最大并发下载 blob 数，对应 -j
  connections: 8               # 每个 blob 的连接数，对应 -x
  min_split_size: 20M          # 启用分片的最小大小，对应 --min-split-size。字节数或 20M 这样的大小
  max_retries: 10              # 每个分片的最大重试次数，对应 --max-retries
ui:
  progress: bar                # 进度显示模式，对应 --progress
platform: ""                   # 目标平台，对应 --platform，如 linux/arm64。空表示本机平台
mirror:
  endpoint: ""                 # 镜像站，对应 -m：内置简称或地址
  path_template: ""            # 路径模板，对应 --mirror-path
  auto: true                   # docker.io 连不上时自动试内置镜像站，对应 --auto-mirror
```

值写错（如 `max_retries: many`）时直接报错，指出是哪个键。`dpull resume` 仍然沿用任务记录的平台；配置文件或环境变量里的 `platform` 和任务不同也不会报错，只有命令行 `--platform` 不同才报错。registry 凭据只从 Docker 的配置文件读取（见常见问题）。

### 查看当前配置

```bash
dpull config show
```

显示使用的配置文件，以及缓存目录、代理、并发数、连接数、分片大小、重试次数、进度模式、平台、自动镜像站和镜像站的当前值（已经合并了 flag、环境变量和配置文件）。

## 命令行选项

### 全局选项

所有子命令都接受这些选项。

```
--config string          配置文件路径（默认 ./dpull.yaml 或 ~/.dpull/config.yaml）
--cache-dir string       缓存目录（默认 ~/.dpull/cache）
--cache-max-size string  缓存上限，如 100G，超出时按最近最少使用回收（默认不限制）
--proxy string           HTTP 代理 URL（覆盖环境变量）
-j, --jobs int           最大并发下载 blob 数（默认 3）
-x, --connections int    每个 blob 的连接数（默认 8）
--min-split-size int     启用分片的最小大小（字节，默认 20971520，即 20MiB）
--max-retries int        每个分片的最大重试次数（默认 10）
--progress string        进度显示模式：bar, plain, json, none（默认 bar）
--platform string        目标平台，如 linux/arm64、linux/arm/v7；多个用逗号分隔（会切换为 --format oci）
-m, --mirror string      镜像站：内置简称（1ms、xuanyuan、daocloud、hubfast、dockerproxy）或地址；需要前缀时写成 host/prefix
--mirror-path string     高级用法：路径模板。留空则直接使用 -m 的地址
--auto-mirror            docker.io 连不上时自动试内置镜像站（默认 true）
--plain-http             使用 HTTP 而非 HTTPS（不安全，仅用于测试）
```

### 下载选项

只用于 `dpull IMAGE`。

```
-o, --output string      输出路径（默认自动生成）。--format oci 时以 .tar 结尾写 oci-archive，否则写目录
--name string            写入产物的镜像名，docker load 后显示这个名字；默认文件名也按它生成
--format string          输出格式：docker 或 oci（默认 docker）
--all-platforms          下载多平台镜像的全部平台（会切换为 --format oci）
-c, --continue           继续中断的下载
--force                  强制重新下载（即使任务存在）
--check-integrity        下载后验证 sha256（默认 true）
--keep-cache             产物写好或推送成功后保留缓存的 blobs 和任务
--no-space-check         跳过下载前的磁盘空间检查
--push string            下载后推送到这个 registry 引用，如 harbor.local/proj/nginx:1.27；不写 -o 时不生成文件
--push-insecure          推送时跳过 TLS 证书校验（自签证书）
--push-plain-http        推送时使用 HTTP
```

### 子命令

```
dpull info IMAGE               查看镜像信息，不下载
dpull ls [TASK_ID|IMAGE]       列出任务，或查看一个任务的每一层
dpull resume [TASK_ID|IMAGE]   恢复任务；不带参数时列出任务
dpull rm TASK_ID... | --all    删除任务和只有它们在用的缓存
dpull mirrors                  列出内置镜像站
dpull config init              生成配置文件模板
dpull config show              显示当前配置
dpull version                  显示版本
```

## 代理配置

代理优先级（从高到低）：

1. `--proxy` 命令行标志
2. 环境变量 `DPULL_NETWORK_PROXY`
3. 配置文件中的 `network.proxy`
4. 环境变量 `HTTP_PROXY` / `HTTPS_PROXY`（以及 `NO_PROXY`）

示例：

```bash
# 使用命令行标志
dpull --proxy http://127.0.0.1:7890 nginx:1.27

# 使用环境变量
export HTTP_PROXY=http://127.0.0.1:7890
dpull nginx:1.27

# 使用配置文件
# 编辑 ~/.dpull/config.yaml，设置 network.proxy
dpull nginx:1.27
```

## 镜像源

`-m` 写镜像站地址或内置简称。镜像自己的仓库路径会接在后面。不写 `-m` 时先访问 docker.io；连不上就自动试内置镜像站（`--auto-mirror=false` 可关掉）。

```bash
dpull mirrors
dpull -m 1ms nginx:1.27
dpull -m https://docker.xuanyuan.me nginx:1.27
```

| 简称 | 地址 | 顺序 |
|---|---|---|
| `1ms` | `docker.1ms.run` | 优先 |
| `xuanyuan` | `docker.xuanyuan.me` | 优先 |
| `daocloud` | `docker.m.daocloud.io` | 备用 |
| `hubfast` | `free.hubfast.cn` | 备用 |
| `dockerproxy` | `dockerproxy.net` | 备用 |

优先的两个站同时探测，谁先返回 manifest 用谁。某一层中途断线，这一层会换到下一个站，其它层不受影响。

```bash
# 1ms.run
dpull -m docker.1ms.run nginx:1.27
# 实际请求：https://docker.1ms.run/library/nginx

# 地址里可以带固定前缀
dpull -m swr.example.com/ddn-k8s/docker.io nginx:1.27
# 实际请求：https://swr.example.com/ddn-k8s/docker.io/library/nginx

# docker load 后的名字。不写则保持原来的名字
dpull -m docker.1ms.run --name mynginx:1.27 nginx:1.27
```

| 镜像源 | `-m` 怎么写 |
|---|---|
| 1ms.run、南大镜像站 | `docker.1ms.run` |
| 华为 SWR ddn-k8s | `HOST/ddn-k8s/docker.io` |
| Harbor Proxy Cache | `HOST/dockerhub-proxy` |

官方镜像 `nginx` 的仓库路径是 `library/nginx`，dpull 会自动补上。

多平台镜像会打印当前选择和可选项。换平台用 `--platform`：

```text
Platform:  linux/amd64
Available: linux/amd64, linux/arm64/v8
```

```bash
dpull --platform linux/arm64 nginx:1.27
```

要同时下载多个平台，见“输出格式与多平台”。

## 进度显示模式

```bash
# 进度条模式（默认）
dpull nginx:1.27

# 纯文本模式
dpull --progress plain nginx:1.27

# JSON 模式（适合 CI/CD）
dpull --progress json nginx:1.27

# 静默模式
dpull --progress none nginx:1.27
```

JSON 模式每行一个事件，`event` 为 `layer_start`、`layer_progress`、`layer_complete` 或 `overall_progress`。`--push` 上传时用同一种进度显示。

## 常见问题

### 1. 下载速度慢

使用代理或镜像源：

```bash
dpull --proxy http://127.0.0.1:7890 nginx:1.27
# 或使用镜像源（如 1ms.run）
dpull -m docker.1ms.run nginx:1.27
```

增加连接数和并发数：

```bash
dpull -x 16 -j 5 nginx:1.27
```

### 2. 网络不稳定，频繁中断

dpull 支持字节级断点续传，直接重新运行相同命令即可：

```bash
dpull nginx:1.27
# 中断后再次运行
dpull nginx:1.27  # 自动从上次中断处继续
```

### 3. 磁盘空间不足

下载前查看镜像大小和本机空间：

```bash
dpull info nginx:1.27
```

空间预检报错时，可以把缓存或输出放到别的盘，或者清理其他任务占用的缓存：

```bash
dpull --cache-dir /data/dpull-cache nginx:1.27
dpull -o /data/nginx_1.27.tar nginx:1.27
dpull rm --all
```

只需要推送到私有仓库时，`--push` 不写 `-o` 不生成 tar，只占缓存的空间。更多规则见“磁盘空间”。

### 4. 认证失败

dpull 从 `$DOCKER_CONFIG/config.json` 或 `~/.docker/config.json` 读取 registry 凭据（`auths` 里的 `auth`、`username`/`password` 或 `identitytoken`），可以先 `docker login` 写入。配了 `credsStore` 或 `credHelpers` 的 registry 不会调用外部凭据助手，dpull 会打印警告并匿名访问。dpull 自己的配置文件不存放凭据。

## 架构设计

### 核心概念

1. **身份与传输分离**：镜像的规范名称（canonical name）与下载传输地址分离，确保 `docker load` 后显示原始镜像名
2. **字节级断点续传**：使用 bitfield 跟踪每个分片的下载状态，支持任意时刻中断和恢复
3. **预签名 URL 处理**：自动处理对象存储的预签名 URL 过期（5-15 分钟），下载时自动刷新
4. **原子状态持久化**：任务状态使用 tmp → fsync → rename 模式，保证断电安全

### 目录结构

```
~/.dpull/
├── cache/
│   ├── blobs/
│   │   └── sha256/
│   │       ├── abc123...  # 完整的 blob
│   │       └── def456.part  # 下载中的 blob
│   └── tasks/
│       └── <task-id>.json  # 任务状态（平台、各平台 manifest、每个 blob 的 bitfield）
└── config.yaml  # 配置文件
```

任务 ID 是镜像名加平台的 sha256 的前 16 位十六进制。缓存里的 blob 按 digest 存放，多个任务共用；manifest、image index 和 config 也作为 blob 缓存，用于写 OCI 输出和推送。mpull 用同样的结构，放在 `~/.mpull/cache`。

## 开发

### 构建

```bash
# 同时构建 dpull 和 mpull，并注入版本信息
make build
```

### 测试

```bash
# 运行所有测试
go test ./...

# 运行特定包的测试
go test ./internal/store -v
```

OCI 输出和推送的集成测试用 go-containerregistry 的内存 registry，包含在 `go test ./...` 里，不需要外部服务。

### 代码结构

```
dpull/
├── cmd/dpull/          # Docker 镜像 CLI
├── cmd/mpull/          # 模型仓库 CLI
├── internal/
│   ├── archive/        # docker-archive tar 与 OCI layout 组装
│   ├── auth/           # Docker 凭据兼容
│   ├── diskspace/      # 剩余空间、空间预检、缓存上限
│   ├── downloader/     # 多连接下载引擎
│   ├── model/          # Hugging Face / ModelScope
│   ├── mirror/         # 内置镜像站与路径模板
│   ├── progress/       # 进度显示
│   ├── push/           # 从缓存推送到 registry
│   ├── ref/            # 镜像引用解析
│   ├── registry/       # Registry V2 API
│   ├── store/          # 内容寻址缓存（引用计数、LRU 回收）和任务状态
│   └── taskcli/        # dpull 和 mpull 共用的 ls / rm
└── pkg/version/        # 版本信息
```

## 许可证

Apache-2.0

## 致谢

- [go-containerregistry](https://github.com/google/go-containerregistry) - 镜像引用解析、推送
- [cobra](https://github.com/spf13/cobra) - CLI 框架
- [viper](https://github.com/spf13/viper) - 配置管理
- [mpb](https://github.com/vbauerster/mpb) - 进度条显示
