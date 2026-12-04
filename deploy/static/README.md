# Sub2API v0.2.27 降智检测静态版

适用于已有同源静态文件入口的 Sub2API 站点。页面在浏览器内运行 ModelTrace，并将用户填写的 API 密钥直接发送到当前站点的 `/v1/responses`。用量、模型权限和 IP 限制继续由 Sub2API 处理。

1. 将发布包里的 HTML 页面放到站点的静态目录，使 `https://你的站点/iqtest.html` 可以打开。已有静态目录时，复制文件即可。若 Nginx 当前将所有请求转给 Sub2API，可以在现有站点配置中加入下面的精确路径规则，替换文件的实际路径并重载 Nginx。

   ```nginx
   location = /iqtest.html {
       alias /var/www/sub2api/iqtest.html;
       default_type text/html;
       add_header X-Frame-Options SAMEORIGIN always;
   }
   ```

   页面自带 CSP，允许内嵌的固定脚本及 WebAssembly。站点如对这个路径另外设置 CSP，需同时允许页面的脚本和 `wasm-unsafe-eval`。以 HTTPS 提供页面，并允许 Sub2API 同源内嵌。

2. 将菜单模板放到 Sub2API 数据目录的 `pages` 子目录，保留文件名 `iqtest.md`。官方 Docker Compose 部署的容器路径为 `/app/data/pages/iqtest.md`。在 **系统设置 → 通用设置 → 自定义菜单页面** 新增 **模型降智检测**，可见角色选择 **普通用户**，页面 URL 填 `md:iqtest`。[菜单模板](iqtest.md)

先直接打开页面确认模型列表能加载，再从用户侧栏打开并使用有模型权限的 API 密钥试跑。页面依赖新版浏览器的 WebAssembly 和 gzip 解压能力。

检测题和结果统计使用 [ModelTrace](https://github.com/xqy2006/ModelTrace/tree/55a2e4a55170423b484d701e9a82ab62b268c811)。[ModelTrace MIT 许可证](licenses/ModelTrace-MIT.txt) · [Go BSD 许可证](licenses/Go-BSD.txt)
