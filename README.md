# Sub2API 模型降智检测

为 Sub2API v0.2.27 提供后台定时检测和只读报告。检测服务使用管理员配置的专用 API 密钥，通过 Sub2API 的 `/v1/responses` 调用模型，模型用量计入专用密钥对应的账户。普通用户从侧栏查看最近一轮及保留期内的历史结果。

报告展示请求模型、最接近的指纹、匹配分数、样本数量和耗时。ModelTrace 使用随机数字挑战估计模型指纹。样本不足、回复未完成或匹配分数低于 80% 时，结果显示「未能判定」。匹配分数反映当前指纹库中候选模型的相对匹配程度，可能受网关路由、模型别名和输出波动影响。[参考项目](https://github.com/1812095643/sub2api-excel2api-plugin) · [ModelTrace 来源和授权](internal/modeltrace/PROVENANCE.md)

## 安装

[下载当前 Linux 安装包](https://github.com/muou000/sub2api-IQtest-plugin/releases/latest/download/sub2api-iqtest-v0.2.0-linux.tar.gz)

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

支持的模型为 `gpt-5.4`、`gpt-5.5`、`gpt-5.6-sol`、`gpt-5.6-terra`、`gpt-5.6-luna`、`gpt-6-astra`、`gpt-6-sol` 和 `gpt-6-luna`。选择站点实际提供并允许专用密钥调用的模型。

没有已保存的调度历史时，服务启动后立即进行首轮检测。重启时根据磁盘记录的上一轮完成时间恢复调度，已到期则立即运行。每轮完成后等待一个检测间隔再开始下一轮。报告只展示保留期内的结果，超期记录会清理。将历史文件放在可写的持久卷或固定目录中，升级时保留该目录。同一个历史文件只由一个检测服务实例使用，以免重复检测和覆盖历史。

## 同源部署与密钥

- 私有环境文件存放在服务器上，避免将它提交到 Git。限制文件权限并保护运行服务的账号。Sub2API 根据调度器访问网关时的来源地址执行密钥 IP 限制，例如同机直连时可能识别为 `127.0.0.1`。配置密钥时以网关实际识别的来源为准。[Sub2API v0.2.27 网络配置示例](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/deploy/config.example.yaml)
- Sub2API URL 菜单会在 iframe URL 中附带登录参数。示例关闭该路径的访问日志，遇到带 `token` 的请求先重定向到干净的 `/iqtest/`，并在反代时剥离 Cookie 和 Authorization。若部署还经过 CDN 或其他网关，也应确认它们不记录这些查询参数。[Nginx 示例](deploy/nginx-iqtest.conf) · [Sub2API v0.2.27 URL 生成](https://github.com/Wei-Shaw/sub2api/blob/v0.2.27/frontend/src/utils/embedded-url.ts)
- `/iqtest/` 可以直接访问，菜单的可见角色只控制侧栏入口。报告包含模型和检测结果，专用 API 密钥仅用于服务端网关请求。

## 从旧版本升级

1. 准备专用 API 密钥、模型列表和持久化路径。停止旧检测服务，启动新版本。
2. 更新 Nginx 的 `/iqtest/` 规则，启用登录参数重定向并清除转发凭据。[Nginx 示例](deploy/nginx-iqtest.conf)
3. 编辑原来的 `md:iqtest` 菜单项，将 URL 改为 `https://your-site/iqtest/`，保留普通用户可见。确认新页面打开后可清理原先部署的 Markdown 模板和静态 HTML 页面。

## 从源码构建

使用 Go 1.22 或更新版本运行测试和编译。打包脚本使用 Python 3 标准库，将两个 Linux 架构的二进制、部署配置和授权文件写入同一个压缩包。

```sh
go test ./...
go vet ./...
python tools/package_linux.py
```

在 Windows 上可以显式指定 Go 可执行文件和输出路径。

```powershell
python tools/package_linux.py --go 'D:\Go\bin\go.exe' --output dist/sub2api-iqtest-v0.2.0-linux.tar.gz
```

[ModelTrace MIT 许可证](internal/modeltrace/modeltrace_LICENSE)
