# Observer v1.3.4 发布说明

- 修复 models.dev v2 目录在新增 Batch 条件后，把整个模型标记为「价格无法解析」的问题。Observer 只导入文本 Token 价格；遇到无法识别的计价条件时跳过整条规则，保留基础价和可用的长上下文、缓存及服务档位价格。普通请求不会套用 Batch 折扣。跳过的规则会在管理页提示。
- **升级后，在「设置 → 价格」点击「立即刷新价格目录」。** 不用重新配置模型映射，也不用切换到 v1。刷新只影响之后的计费，不会补扣或重算历史费用。
- 延续 **schema3 / `observer_features=4`** 和 CPA **v8.0.30 / 插件 schema 6** 的 HTTP 兼容下限；SDK 沿用 v1.3.3 的 **v8.1.8**。本次不改变请求路由、数据库格式或既有升级要求。从 v1.3.0 或更早版本升级时，请先核对 [v1.3.1 说明](https://github.com/fengwk/cliproxyapi-observer/blob/v1.3.1/docs/release-notes-v1.3.1.md)。
- 前端测试用间接依赖 `ws` 更新到 `8.23.0`，修复 npm 安全审计报告的问题；不影响插件运行时依赖。

提供 **Linux amd64、Linux arm64、macOS arm64** 三个平台的原生安装包，请用 `checksums.txt` 验证下载文件。
