# Sub2API 模型降智检测

独立运行的 Sub2API 用户侧扩展。用户在侧栏打开「模型降智检测」，填写自己的 Sub2API API 密钥并选择模型。服务为每个模型生成一条随机数字挑战，走 Sub2API 的 `/v1/responses`，并展示请求模型、最接近的指纹、匹配分数、样本数量和耗时。每轮最多并行检测 4 个模型，按所用密钥正常计入 Sub2API 用量。

这里用 [参考项目](https://github.com/1812095643/sub2api-excel2api-plugin) 的 ModelTrace 来检查返回样本与模型指纹的一致性。样本低于判定要求、响应未完成或匹配分数低于 80% 时显示「未能判定」。匹配分数只表示在当前指纹库候选中的相对匹配程度。线路调度、模型别名和采样波动都可能影响结果。出现不匹配时可间隔一段时间后再测几次。

## 静态版安装

Sub2API v0.2.27 站点可把单个 HTML 页面放到同源静态目录，再把 `md:iqtest` 添加到普通用户菜单。浏览器直接请求站点的 `/v1/responses`，并在本地完成指纹计算。[下载静态安装包](https://github.com/muou000/sub2api-IQtest-plugin/releases/latest/download/sub2api-iqtest-static.zip) · [两步安装](deploy/static/README.md)

使用 Python 3 和 Go 1.22 或更新版本构建静态包。

```sh
python tools/package_static.py
```

## 独立服务版安装到 Sub2API 用户侧栏

以 Sub2API v0.2.7 为接入基准。官方 `.s2plugin` 配置页位于管理员区，因此本项目通过独立进程和用户侧自定义菜单接入。页面模板走 Sub2API 的 Markdown 模式，避免 URL 型菜单把登录会话令牌放到 iframe URL 中。浏览器只在用户提交检测时通过 `Authorization` 发送用户填写的 API 密钥。<br>
[官方用户路由](https://github.com/wei-shaw/sub2api/blob/v0.2.7/frontend/src/router/index.ts) · [自定义页面实现](https://github.com/wei-shaw/sub2api/blob/v0.2.7/frontend/src/views/user/CustomPageView.vue) · [URL 型菜单行为](https://github.com/wei-shaw/sub2api/blob/v0.2.7/frontend/src/utils/embedded-url.ts)

1. 下载与服务器架构匹配的发行包并解压。在部署机器上启动独立服务，把 `IQTEST_SUB2API_URL` 设为该服务可访问的 Sub2API 网关地址。同机 Nginx 反代时可使用下面的启动命令。

   ```sh
   IQTEST_SUB2API_URL=http://127.0.0.1:8080 \
   IQTEST_TRUSTED_PROXY=127.0.0.1 \
   ./sub2api-iqtest
   ```

2. 将反代示例合并到 Sub2API 已有的 HTTPS `server` 块。反代必须保留 `/iqtest/` 前缀，并允许该页面从 Sub2API 同源内嵌。如果 Nginx 在容器内运行，请使用其可访问的检测服务地址，并设置对应的可信代理 IP。[Nginx 示例](deploy/nginx-iqtest.conf)
3. 将页面模板复制到 Sub2API 数据目录的 `pages` 子目录，文件名为 `iqtest.md`。官方 Docker Compose 部署中的容器路径为 `/app/data/pages/iqtest.md`，应放在持久卷内。其他部署使用实际的 `pricing.data_dir` 目录。[Markdown 页面模板](deploy/iqtest.md) · [官方页面处理器](https://github.com/wei-shaw/sub2api/blob/v0.2.7/backend/internal/handler/page_handler.go)
4. 在 Sub2API 后台进入 **系统设置 → 通用设置 → 自定义菜单页面**，新增名字为 **模型降智检测** 的项目，将 **可见角色** 设为 **普通用户**，**页面 URL** 填 `md:iqtest`，然后保存。普通用户登录后即可从侧栏打开。

也可以先用浏览器打开站点的 `/iqtest/` 检查反代和页面加载。直达页面可以加载静态界面，每次检测仍需有效的 Sub2API API 密钥。

## 服务配置

| 环境变量 | 用途 |
| --- | --- |
| `IQTEST_SUB2API_URL` | 必填。可信的 Sub2API 网关基础地址，例如 `http://127.0.0.1:8080`。也可填以 `/v1` 结尾的基础地址。 |
| `IQTEST_LISTEN` | 监听地址，默认 `127.0.0.1:8099`。 |
| `IQTEST_MODELS` | 可选。以逗号分隔的用户页面模型列表，建议只填本实例开放的模型。默认显示全部 8 个受支持的请求模型。 |
| `IQTEST_TRUSTED_PROXY` | 直接连接独立检测服务的反代 IP。配置后，检测服务仅接受该代理提供的 `X-IQTest-Client-IP`。留空时使用 TCP 对端地址。 |

支持请求的模型 ID 为 `gpt-5.4`、`gpt-5.5`、`gpt-5.6-sol`、`gpt-5.6-terra`、`gpt-5.6-luna`、`gpt-6-astra`、`gpt-6-sol` 和 `gpt-6-luna`。用户密钥需要具有所选模型的访问权限。每把密钥同一时间可跑一轮，检测请求最长约 120 秒。服务仅将密钥用于当前请求，不持久化密钥或检测记录。

使用 API 密钥 IP 白名单或黑名单的部署，需要确认传给 Sub2API 的是真实客户端地址。外层反代要覆盖 `X-IQTest-Client-IP`，检测服务要配置这台反代的直接连接 IP，Sub2API 的可信代理配置也要识别直接连接它的检测服务地址。生产开放前，用同一受限密钥分别从允许和不允许的地址验证规则。[Sub2API 可信代理示例](https://github.com/wei-shaw/sub2api/blob/v0.2.7/deploy/config.example.yaml)

## 从源码运行

需要 Go 1.22 或更新版本。

```sh
go test ./...
go vet ./...
go build -trimpath -o sub2api-iqtest .
IQTEST_SUB2API_URL=http://127.0.0.1:8080 ./sub2api-iqtest
```

Windows 可在 PowerShell 中运行。

```powershell
$env:IQTEST_SUB2API_URL = 'http://127.0.0.1:8080'
go run .
```

[ModelTrace 来源和授权](internal/modeltrace/PROVENANCE.md) · [MIT 许可证](internal/modeltrace/modeltrace_LICENSE)
