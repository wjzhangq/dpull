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

# 指定平台
dpull --platform linux/arm64 nginx:1.27

# 加载到 Docker
docker load -i nginx_1.27.tar
```

### 断点续传

```bash
# 启动下载
dpull docker.io/lmsysorg/sglang:v0.5.15

# 中断后（Ctrl-C 或网络故障），继续下载
dpull docker.io/lmsysorg/sglang:v0.5.15

# 或者使用 --continue 标志
dpull --continue docker.io/lmsysorg/sglang:v0.5.15
```

### 参考包：复用已有的层

升级镜像时，旧版本的 tar 里往往已有大部分层。用 `--ref` 指定旧包，摘要相同的层直接从包里复制，不再下载。复制时会重新校验 sha256，对不上的层照常下载。`--ref` 可写多次。

```bash
dpull --ref sglang_v0.5.14.tar docker.io/lmsysorg/sglang:v0.5.15
# Layer 1/40 copied from reference (31460312 bytes)
# ...
# Reused 37 of 40 layers from reference
```

参考包按文件名找层：`<sha256>.tar.gz`（dpull 生成的包）、`blobs/sha256/<sha256>`（OCI 归档）。`docker save` 导出的层是解压后的，摘要与仓库里的压缩层不同，匹配不上。

### 缓存放在当前目录

默认情况下缓存放在输出文件旁边，按 `名称.part序号` 命名：`.part0` 是 config，`.part1` 起依次是各层。中断后在同一目录重跑同一条命令即可续传，`dpull resume` 也能找到它。打包完成后这些文件会删除，`--keep-cache` 可保留。

```bash
dpull nginx:1.27
# 下载中：nginx_1.27.part0  nginx_1.27.part1  nginx_1.27.part2 ...
# 完成后：nginx_1.27.tar
```

`--local-cache=false` 改回共享缓存目录（`--cache-dir`，默认 `~/.dpull/cache`），按摘要存放，不同镜像间可共用。

### 任务管理

```bash
# 列出所有任务
dpull ls

# 恢复指定任务
dpull resume <task-id>

# 删除任务和缓存
dpull rm <task-id>

# 删除所有任务
dpull rm --all
```

### 查看镜像信息

```bash
# 查看镜像详情（不下载）
dpull info nginx:1.27
```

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

文件先进入 `~/.mpull/cache`，校验通过后硬链接到输出目录。中断后重跑同一条命令会从分片继续。也可以直接粘贴仓库页面地址，例如 `https://huggingface.co/Qwen/Qwen2.5-7B-Instruct/tree/main`。

## 配置文件

### 生成默认配置

```bash
dpull config init
```

这会在 `~/.dpull/config.yaml` 创建配置文件：

```yaml
# dpull 配置文件

# 默认设置
defaults:
  platform: ""              # 目标平台（如 linux/amd64, linux/arm64）
  connections: 8            # 每个 blob 的连接数
  jobs: 3                   # 最大并发下载 blob 数
  min_split_size: "20M"     # 启用分片的最小大小
  max_tries: 10             # 每个分片的最大重试次数
  check_integrity: true     # 下载后验证 sha256

# 缓存设置
cache:
  dir: ~/.dpull/cache       # 缓存目录
  max_size: "100G"          # 最大缓存大小（暂未实现）
  keep_after_success: false # 成功创建 tar 后保留 blobs

# 网络设置
network:
  proxy: ""                 # HTTP 代理（如 http://127.0.0.1:7890）
  timeout: "60s"            # 请求超时
  connect_timeout: "15s"    # 连接超时
  user_agent: "dpull/1.0"   # User Agent

# 认证（可选）
# 此处的凭据仅在 ~/.docker/config.json 中未找到时使用
auth:
  registries: {}
    # docker.io:
    #   username: "myuser"
    #   password: "mypass"
    # ghcr.io:
    #   username: "myuser"
    #   password_env: "GITHUB_TOKEN"

# 镜像配置（可选）
# mirror:
#   endpoint: "docker.1ms.run"
```

### 查看当前配置

```bash
dpull config show
```

## 命令行选项

### 全局选项

```
--cache-dir string       任务状态目录；--local-cache=false 时也存放 blobs（默认 ~/.dpull/cache）
--config string          配置文件路径
--proxy string           HTTP 代理 URL（覆盖环境变量）
-j, --jobs int           最大并发下载 blob 数（默认 3）
-x, --connections int    每个 blob 的连接数（默认 8）
--min-split-size int     启用分片的最小大小（字节，默认 20MB）
--max-retries int        每个分片的最大重试次数（默认 10）
--progress string        进度显示模式：bar, plain, json, none（默认 bar）
--platform string        目标平台（如 linux/amd64, linux/arm64）
-m, --mirror string      镜像站地址，如 docker.1ms.run；需要前缀时写成 host/prefix
--name string            写入 tar 的镜像名，docker load 后显示这个名字
--mirror-path string     高级用法：路径模板。留空则直接使用 -m 的地址
--plain-http             使用 HTTP 而非 HTTPS（不安全，仅用于测试）
```

### 下载选项

```
-o, --output string      输出 tar 文件路径（默认自动生成）
-c, --continue           继续中断的下载
--force                  强制重新下载（即使任务存在）
--check-integrity        下载后验证 sha256（默认 true）
--keep-cache             成功创建 tar 后保留缓存的 blobs
--local-cache            缓存放在输出文件旁，命名为 名称.part0、名称.part1 ...（默认 true，=false 用 --cache-dir）
--ref string             参考包（已有的镜像 tar），摘要相同的层直接复制；可写多次
```

## 代理配置

代理优先级（从高到低）：

1. `--proxy` 命令行标志
2. 配置文件中的 `network.proxy`
3. 环境变量 `HTTP_PROXY` / `HTTPS_PROXY`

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

下载前查看镜像大小：

```bash
dpull info nginx:1.27
```

清理未完成的任务：

```bash
dpull rm --all
```

### 4. 认证失败

确保 `~/.docker/config.json` 包含正确的凭据，或在配置文件中配置：

```yaml
auth:
  registries:
    docker.io:
      username: "your-username"
      password: "your-password"
```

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
│   ├── blobs/              # 仅 --local-cache=false 时使用
│   │   └── sha256/
│   │       ├── abc123...  # 完整的 blob
│   │       └── def456.part  # 下载中的 blob
│   └── tasks/
│       └── <task-id>.json  # 任务状态（包含 bitfield）
└── config.yaml  # 配置文件

./                          # 默认（--local-cache）：缓存在输出文件旁
├── nginx_1.27.part0        # config
├── nginx_1.27.part1 ...    # 各层，下载中直接写入
└── nginx_1.27.tar          # 完成后生成，part 文件随即删除
```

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

# 集成测试（需要本地 registry）
make test-integration
```

### 代码结构

```
dpull/
├── cmd/dpull/          # Docker 镜像 CLI
├── cmd/mpull/          # 模型仓库 CLI
├── internal/
│   ├── archive/        # docker-archive tar 组装
│   ├── auth/           # Docker 凭据兼容
│   ├── config/         # 配置文件加载
│   ├── downloader/     # 多连接下载引擎
│   ├── model/          # Hugging Face / ModelScope
│   ├── mirror/         # 镜像源模板渲染
│   ├── progress/       # 进度显示
│   ├── ref/            # 镜像引用解析
│   ├── registry/       # Registry V2 API
│   └── store/          # 内容寻址缓存和任务状态
└── pkg/version/        # 版本信息
```

## 许可证

Apache-2.0

## 致谢

- [go-containerregistry](https://github.com/google/go-containerregistry) - 镜像引用解析
- [cobra](https://github.com/spf13/cobra) - CLI 框架
- [viper](https://github.com/spf13/viper) - 配置管理
- [mpb](https://github.com/vbauerster/mpb) - 进度条显示
