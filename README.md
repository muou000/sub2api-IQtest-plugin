# Sub2API 模型降智检测

为 Sub2API v0.2.27 提供按分组的定时检测和只读报告。原生插件自动读取 OpenAI OAuth 账号所属的分组和可调度状态。每轮从各组抽取一个可调度账号，使用宿主授权的短期出站身份检测模型。普通用户从侧栏按分组查看近期结果。

报告展示请求模型、最接近的指纹、匹配分数、样本数量和耗时。ModelTrace 使用随机数字挑战估计模型指纹。样本不足、回复未完成或 V6 指纹规则拒绝归因时，结果显示「未能判定」。V6 分数反映候选模型的归因概率，并考虑未知来源。结果可能受网关路由、模型别名和输出波动影响。 [参考项目](https://github.com/1812095643/sub2api-excel2api-plugin) · [ModelTrace 来源和授权](internal/modeltrace/PROVENANCE.md)

## 安装原生插件

v0.4.2 原生包适用于 Linux AMD64 和 ARM64 上的 Sub2API v0.2.27。升级时，在「插件管理」停用旧插件，再上传同 ID 的新包并启用。保持原来的历史文件路径可继续查看旧记录。 [下载安装包](https://github.com/muou000/sub2api-IQtest-plugin/releases/download/v0.4.2/sub2api-iqtest-0.4.2.s2plugin) · [发布者公钥](https://github.com/muou000/sub2api-IQtest-plugin/releases/download/v0.4.2/sub2api-iqtest-0.4.2.trusted-publisher.yaml)

1. 将随包提供的 `trusted-publisher.yaml` 中的发布者公钥合并到 Sub2API 主配置的 `plugins.trusted_publishers` 下，保留现有发布者条目。重启 Sub2API 以加载配置。
2. 在「插件管理」上传 `.s2plugin`，核对签名状态，再启用插件。Sub2API v0.2.27 只允许同时启用一个 OpenAI OAuth 出站插件，灰度比例最低为 1%。命中灰度的请求会由本插件转发。首次部署可用 1% 检查 OAuth 链路。 [原生插件能力](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/backend/pkg/pluginapi/README.md)
3. 在插件配置页打开「启用定时检测」并保存。分组留空时自动检测宿主发现的 OpenAI OAuth 分组，模型留空时检测 `gpt-6-sol`。也可指定分组和模型。默认间隔为 30 分钟，历史保留 7 天，报告监听 `127.0.0.1:8099`，首次运行前至少等待 20 秒。配置保存后，监听地址或历史文件的运行错误会显示在状态区。
4. 将同域 `/iqtest/` 反代到插件报告端口，并把该同域完整 HTTPS 地址设置为普通用户的自定义菜单 URL。已有同域菜单时可继续使用。Sub2API 在容器内运行时，反代需要能连接容器内的报告服务。 [Nginx 示例](deploy/nginx-iqtest.conf)

宿主会提供账号所属的分组 ID，页面使用「分组 #ID」展示。Sub2API v0.2.27 的插件接口不提供分组名称、模型映射和分组网关路由。检测直接抽样组内可调度的 OpenAI OAuth 账号，调用会消耗该账号的上游额度。报告只展示分组和检测结果。浏览器可直接请求报告地址，菜单可见角色控制侧栏入口。 [宿主账号目录实现](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/backend/internal/service/openai_plugin_account_directory.go)

## 探测日志

原生分组探测使用账号的 OAuth 出站连接，Sub2API v0.2.27 的插件宿主会丢弃插件进程的标准输出与错误输出。v0.4.2 在历史文件旁写入 `.log` 诊断文件。使用默认历史路径时，诊断文件位于 `data/iqtest-history.json.log`，相对于 Sub2API 进程的工作目录。每轮记录分组、模型、响应格式、HTTP 状态和失败代码。文件达到约 2 MiB 时轮转并保留一个备份。 [Sub2API 插件进程配置](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/backend/internal/service/plugin_runtime.go)

## v0.2.0 独立服务安装

[历史发行包](https://github.com/muou000/sub2api-IQtest-plugin/releases/download/v0.2.0/sub2api-iqtest-v0.2.0-linux.tar.gz)

1. 解开 Linux 发行包，进入解压后的目录。通过 `uname -m` 确认架构，`x86_64` 使用 `linux-amd64`，`aarch64` 使用 `linux-arm64`。在部署目录创建权限为 `600` 的 `iqtest.env`，填入站点网关地址、专用 API 密钥和模型列表。网关地址应指向可信的 Sub2API 实例，同机部署可以使用 `http://127.0.0.1:8080`。将历史文件路径指向服务账号可写的持久化目录。[环境变量示例](deploy/iqtest.env.example)

   ```sh
   tar -xzf sub2api-iqtest-v0.2.0-linux.tar.gz
   cd sub2api-iqtest-v0.2.0-linux
   cp -n deploy/iqtest.env.example iqtest.env
   chmod 600 iqtest.env
   ```

   修改私有配置后加载环境变量，启动对应架构的程序。正式部署可交给现有的进程管理器，使用同一份环境配置和持久化目录。

   ```sh
   set -a
   . ./iqtest.env
   set +a
   ./linux-amd64/sub2api-iqtest
   ```

2. 将 Nginx 配置加入 Sub2API 现有的 HTTPS `server` 块，测试配置后重载。把 `/iqtest/` 完整转发到检测服务，允许该路径被 Sub2API 同源 iframe 嵌入。根据部署调整上游地址，保证 Nginx 能访问服务监听端口。先直接打开站点的 `/iqtest/` 确认报告可读。[Nginx 示例](deploy/nginx-iqtest.conf)
3. 在 Sub2API 后台打开 **系统设置 → 通用设置 → 自定义菜单页面**，添加 **模型降智检测**，可见角色选择 **普通用户**。页面 URL 填站点的同源完整 HTTPS 地址 `https://your-site/iqtest/`，保留末尾斜杠。可选隐藏「新窗口打开」按钮。Sub2API 直接使用官方 URL iframe 模式，页面独立于 Markdown 目录，接入只需配置菜单和反代。[Sub2API v0.2.27 自定义页面](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/frontend/src/views/user/CustomPageView.vue)

## 配置与历史

| 环境变量 | 用途 |
| --- | --- |
| `IQTEST_SUB2API_URL` | 必填。可信的 Sub2API 网关基础地址，可带 `/v1` 后缀。 |
| `IQTEST_API_KEY` | 必填。仅配置在检测服务端的专用 Sub2API API 密钥，应具备所选模型的调用权限。 |
| `IQTEST_MODELS` | 必填。以逗号分隔的模型 ID 列表。 |
| `IQTEST_INTERVAL` | 检测间隔，默认 `30m`。使用至少 `1s` 的 Go 时长，例如 `30m` 或 `2h`。 |
| `IQTEST_HISTORY_WINDOW` | 历史保留时长，默认 `168h`。使用至少 `1s` 的 Go 时长。 |
| `IQTEST_DATA_FILE` | 历史文件路径，默认 `./iqtest-history.json`，相对于服务的工作目录。 |
| `IQTEST_LISTEN` | HTTP 监听地址，默认 `127.0.0.1:8099`。 |

新版 V6 已收录 `gpt-6-astra`、`gpt-6-luna`、`gpt-6-sol`、`gpt-6.1-sol`、`gpt-6.1-terra`、`gpt-6.2-astra` 和 `gpt-6.2-sol`，以及库中的其他指纹模型。超出当前指纹库的模型可以配置 Responses 可用性检测，成功时显示「可用 · 待校准」。 [V6 官方模型列表](https://github.com/xqy2006/ModelTrace/blob/09a0ae5009d943aa6cb5dd3c914b83b7e70826ac/README.md)

没有已保存的调度历史时，服务启动后立即进行首轮检测。重启时根据磁盘记录的上一轮完成时间恢复调度，已到期则立即运行。每轮完成后等待一个检测间隔再开始下一轮。报告只展示保留期内的结果，超期记录会清理。将历史文件放在可写的持久卷或固定目录中，升级时保留该目录。同一个历史文件只由一个检测服务实例使用，以免重复检测和覆盖历史。

## 同源部署与密钥

- 私有环境文件存放在服务器上，避免将它提交到 Git。限制文件权限并保护运行服务的账号。Sub2API 根据调度器访问网关时的来源地址执行密钥 IP 限制，例如同机直连时可能识别为 `127.0.0.1`。配置密钥时以网关实际识别的来源为准。[Sub2API v0.2.27 网络配置示例](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/deploy/config.example.yaml)
- Sub2API URL 菜单会在 iframe URL 中附带登录参数。示例关闭该路径的访问日志，遇到带 `token` 的请求先重定向到干净的 `/iqtest/`，并在反代时剥离 Cookie 和 Authorization。若部署还经过 CDN 或其他网关，也应确认它们不记录这些查询参数。[Nginx 示例](deploy/nginx-iqtest.conf) · [Sub2API v0.2.27 URL 生成](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/frontend/src/utils/embedded-url.ts)
- `/iqtest/` 可以直接访问，菜单的可见角色只控制侧栏入口。报告包含模型和检测结果，专用 API 密钥仅用于服务端网关请求。

## 从旧版本升级

1. 停止旧独立服务或在插件管理中停用旧插件。上传并启用 v0.4.2，在插件配置页指定旧历史文件路径时可保留记录。保存时会移除旧配置中的密钥和网关地址。
2. 确认 Nginx 的 `/iqtest/` 规则转发到新插件的报告端口，并清理菜单访问附带的登录参数。 [Nginx 示例](deploy/nginx-iqtest.conf)
3. 原菜单可继续使用同源 `/iqtest/` URL。仍在使用 `md:iqtest` 的站点可将其改成完整同源 HTTPS 地址。报告把旧记录标记为旧版历史，新记录按分组显示。

## 从源码构建

使用 Go 1.27.4 和 Python 3 构建签名包。构建脚本生成 Linux AMD64 和 ARM64 运行时、公钥配置及 SHA-256 文件。首次构建在本机用户目录生成 Ed25519 私钥，后续构建沿用同一私钥，以保持发布者身份不变。

```sh
go test -tags=s2plugin ./...
go vet -tags=s2plugin ./...
python tools/package_s2plugin.py
```

在 Windows 上可以显式指定 Go 可执行文件。

```powershell
python tools/package_s2plugin.py --go 'D:\Go\bin\go.exe'
```

[ModelTrace MIT 许可证](internal/modeltrace/modeltrace_LICENSE)
