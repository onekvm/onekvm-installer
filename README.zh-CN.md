# OneKVM Installer

[English](README.md) | 简体中文

在设备上安装、升级或重装 OneKVM。安装器下载或校验 `.img`，按需要收集首次启动设置，写入对应存储并校验结果。界面语言为 English、简体中文和繁體中文。

## 支持的设备

| 设备 | 架构 | Profile | 安装目标 |
| --- | --- | --- | --- |
| NanoKVM SG200x（Cube、PCIe、Lite） | `riscv64` | `nanokvm` | SD 卡 |
| NanoKVM Pro Desk | `arm64` | `pro-sd` | SD 卡，直接写入 |
| NanoKVM Pro Desk | `arm64` | `pro-emmc` | eMMC，经恢复安装 |

NanoKVM Pro PCIe 还不能安装，仓库里没有对应的设备树和镜像。Pro 的 SD 安装需要匹配的 SPL，写入前会检查。

## 安装

```sh
curl -fsSL onekvm.sh | sh
```

脚本按 `riscv64` 或 `arm64`，从 [最新 Release](https://github.com/onekvm/onekvm-installer/releases/latest) 下载安装包，校验 SHA-256 后启动。

指定镜像：

```sh
curl -fsSL onekvm.sh \
  | sh -s -- install --url 'https://mirror.example/onekvm-nanokvm.img'
```

安装包改从其他地址下载：

```sh
curl -fsSL onekvm.sh \
  | ONEKVM_INSTALLER_RELEASE_URL=https://mirror.example/installer sh
```

设备需要 Linux，以及这些命令：`curl`、`uname`、`mktemp`、`awk`、`sha256sum`、`tar`、`chmod`、`rm`。

### Public Preview

设备能启动时，请先备份数据，再通过 SSH 执行以下命令。

```sh
curl -fsSL https://tmp-file.onekvm.org/nanokvm/preview/onekvm.sh | sh
```

安装器会查找当前设备的最新预览镜像，支持 SG200x NanoKVM（`riscv64`）和 NanoKVM Pro Desk（`arm64`）。Pro Desk 同时提供 SD 和 eMMC 镜像时，请选择要写入的介质。没有对应镜像时，可以指定匹配的签名镜像，或等待该机型发布预览版。安装器会验证镜像并在写入前要求确认。

指定版本可用 `install --url <签名镜像地址>`。无法开机的设备不能运行此脚本。使用 SD 卡安装时，请保留原卡，将对应机型的 IMG 写到备用卡。写入会清空所选卡，换卡前请断开全部供电。

## 安装步骤

1. 选择语言。
2. 传入 `--iam-pro` 时查看联网与硬件使用项目。「详情」显示客户端软件、连接目标和风险点数量。关闭可选联网功能后可继续；关闭处理器、内存、存储或 Linux 内核时不能继续。
3. 选择 GitHub、HTTP(S) 地址或本地的签名镜像（`.img`、`.img.gz`、`.img.xz`）。
4. 验证发布者签名、SHA-256、机型和存储类型。
5. 已安装 OneKVM 时，选择原地升级（保留全部数据）、保留配置重装或全新安装。全新安装会创建管理员并设置时区。
6. 分别设置有线网络和 Wi-Fi。
7. 检查当前设备和所选镜像。
8. 确认目标磁盘。
9. 写入并校验镜像，然后立即或稍后重启。

此页仅在 `install --iam-pro`、`upgrade --iam-pro` 或 `prepare --iam-pro` 时显示，在请求镜像前检查选择。关闭「连接互联网」或「下载镜像」后需要本地镜像，传入的 `--url` 也不会下载。进入本页前，启动脚本的下载已发生；选择不会修改当前运行系统。

禁用策略需要镜像支持，旧镜像会在写入前被拒绝。安装后的首次启动会写入 IPv4 / IPv6 的 OUTPUT、FORWARD 独立防火墙链，保留原有规则。关闭互联网后允许回环、私网、链路本地、多播和 DHCP，阻止公网目标，也会阻止使用公网 IPv6 地址的局域网连接；局域网代理仍可能代为联网。关闭 DNS 会禁用系统解析及普通 DNS / DoT，应用自行实现的 DoH 不受这一项控制。NTP、mDNS 分别关闭；发现服务、STUN / TURN、ACME、在线系统更新、扩展软件源和在线安装由相应客户端拒绝。本地系统更新和依赖齐全的本地扩展包仍可用；网络虚拟媒体由扩展提供。

域名只表示连接目标，不表示恶意；攻击风险注明控制链路、控制服务器或存在实际可利用漏洞等前提。风险点数量是提示条目数，不代表已确认的漏洞数量。硬件高频噪音是特定采集条件下可能存在的侧信道，不表示本设备已确认泄漏。允许某项不会自动配置 TURN 或启用 ACME。策略格式及恢复方法见[安装时网络策略](../onekvm-core/docs/network-policy.md)。

写入前会显示目标磁盘。写入会清空该磁盘。确认页、JSON 和最后的访问提示不显示 Wi-Fi 密码。

### 升级与重装

| 模式 | 结果 |
| --- | --- |
| 升级系统（保留全部数据） | 将已校验镜像写入非活动 A/B 根槽并更新对应引导文件，保留分区布局、系统配置、账号、已装扩展、扩展数据和个人文件。支持从 0.1.0 和 0.2.0 系统升级（兼容 32 MiB `/boot`、ext4 userdata、只读 userdata 写租约，并自动修复老系统插件数据与系统目录权限及 0.1.0 `config.json` 空列表迁移）。目标版本不能低于当前版本。 |
| 保留系统配置 | 重建磁盘分区，保留账号、密码、MFA、网络、Wi-Fi、SSH 公钥及启动策略、视频、USB 和时区。跳过账号和网络初始化。目标版本不能低于当前版本。 |
| 全新安装 | 重建磁盘分区，重新设置账号、时区和网络。 |

两种重装模式都会清除已装扩展、扩展数据、扩展登录绑定和个人文件。设置引用的外部文件，例如自定义证书，留在原处。原地升级保留以上全部内容，且重启前保持当前活动槽位不变。

### 各机型

- NanoKVM 写入 SD 卡。安装器先在内存中准备自身的恢复环境，用镜像里配套的 FIP、内核和环境替换旧引导，然后重启，并从内存写入完整镜像。重装要求镜像 FIP 与设备现有固件一致；从原厂安装使用镜像 FIP，恢复过程保留该 FIP。
- 从原厂系统安装时，Pro Desk 直接写入 SD 镜像，并保留 eMMC 引导固件和 U-Boot 环境。eMMC 镜像先暂存，再重启进入恢复安装。
- Pro 重装当前启动介质，选择对应的 SD 或 eMMC 镜像。U-Boot 及其环境保持不变。
- 恢复环境会再次校验镜像和配置，把完整镜像载入内存，校验写盘结果，再应用配置。
- 镜像带早期显示时，Pro 在屏幕上显示准备、写入、收尾和暂停。否则进度和错误输出到串口。
- 安装完成后 `/boot` 为 128 MiB。

## 命令

直接运行 `onekvm-installer` 会打开向导。下面的命令只读：

```sh
./onekvm-installer inspect
./onekvm-installer network --interface eth0
./onekvm-installer releases
./onekvm-installer releases --profile nanokvm --tag v0.1.0
./onekvm-installer verify --image /data/OneKVM.img --profile nanokvm
./onekvm-installer solution --image /data/OneKVM.img
./onekvm-installer solution --image /data/OneKVM.img --json
```

签名镜像可用相同的发布者证书离线验证。旧版无签名镜像会被拒绝，请选择适用于该设备的签名版本。自用镜像可在暂存时签名，再用 `ONEKVM_IMAGE_TRUST` 指定单独准备的 PEM 公共证书文件。此设置适用于 `verify`、`install`、`prepare` 和 `arm`。正式安装器内置发布者证书。

暂存空间须能容纳完整解压镜像。直写 SD 在内存中暂存，其他目标先暂存到用户数据分区，进入安装器恢复环境后还需要足够的内存加载完整镜像。`.img.xz` 需要设备上的 `xz` 命令，也可在另一台机器上解压后选择得到的签名 `.img`。

`install`、`upgrade` 和 `prepare` 也可以直接给镜像 URL。文件先下载到临时目录，再按本地镜像同样校验：

```sh
./onekvm-installer install --url https://mirror.example/onekvm-nanokvm.img
./onekvm-installer upgrade --url https://mirror.example/onekvm-nanokvm.img
./onekvm-installer prepare --mirror https://mirror.example/onekvm-nanokvm.img
```

`inspect`、`network`、`releases` 和 `verify` 输出 JSON。`solution` 检查当前设备或本地镜像，列出阻断问题和可修复项。非交互运行必须带 `--image`。先查看修复方案：

```sh
./onekvm-installer solution \
  --image /data/OneKVM.img \
  --repair pro.sd-boot.firmware \
  --json
```

交互修复会先说明影响范围，写入固件前再确认。`--lang auto|en|zh|zh-TW` 选择语言，`auto` 跟随系统语言。

## 开发

本仓库是独立的 Go 工程。需要 Go 1.23 或更高版本、`make` 和常见 shell 命令。依赖在 `vendor/` 中，Makefile 会关闭上级 Go workspace。

```sh
make help       # 查看目标
make build      # 构建当前架构
make test       # 运行测试和 go vet
make check      # 运行格式、脚本检查、测试和 vet
make release    # 构建 Linux riscv64 和 arm64 二进制
make package    # 生成 dist/v<VERSION>/ 发布文件
```

### 发布预览版

使用 OpenSSL 和各架构对应的 P-256 公钥证书打包两个架构的安装器。通过 `PREVIEW_VERSION` 单独指定安装器版本，默认在安装器版本后加 `-preview`。

```sh
make package-preview \
  PREVIEW_CERT_RISCV64=/path/to/nanokvm.cert.pem \
  PREVIEW_CERT_ARM64=/path/to/nanokvm-pro.cert.pem
```

将 `dist/preview/` 中的文件发布到 `PREVIEW_URL`，默认为 `https://tmp-file.onekvm.org/nanokvm/preview`。单独维护 `latest.json`，不要把它加入安装器校验清单。更新某个机型时，先将签名镜像上传到同一主机带版本号的 HTTPS 地址。使用线上最新的索引副本，首次发布时可从空目录开始。`IMAGE` 指向本地签名文件，`IMAGE_URL` 是该文件的公开地址，文件名必须一致。

```sh
python3 scripts/preview-index.py latest.json pro-sd "$IMAGE" "$IMAGE_URL"
```

原子替换站点上的 `latest.json` 并刷新缓存。索引按 `nanokvm`、`pro-sd` 和 `pro-emmc` 分别记录镜像的 `url`、字节数 `size` 和 `sha256`。未发布的目标可以省略，更新时保留其他目标的条目。签名密钥不变且镜像格式兼容时，无需重编安装器。显式指定 `--image` 或 `--url` 会跳过索引，指定 `--tag` 或 `--catalog` 会使用 GitHub。

交叉编译 NanoKVM：

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=riscv64 \
  go build -mod=vendor -trimpath \
  -o dist/onekvm-installer ./cmd/onekvm-installer
```

机型代码在 `internal/machines`，共用安装流程在 `internal/installer`。`onekvm_test` build tag 可在开发机上启用全部机型。

## 发布

GitHub Actions 在推送和 PR 时检查并打包。与 `internal/buildinfo/version.go` 版本一致的 `v*` tag 会发布 Linux `riscv64`、`arm64` 二进制、`THIRD_PARTY_NOTICES.txt`、`SHA256SUMS` 和 `onekvm.sh`。

`https://onekvm.sh` 提供这个脚本。可选的 [Cloudflare Worker](cloudflare-worker/README.md) 把脚本返回给 `curl`，其他客户端重定向到项目主页。Cloudflare 标记为中国的请求，通过 Worker 下载校验文件和安装器二进制。

## 许可证

GNU General Public License v3.0。见 [`LICENSE`](LICENSE)。
