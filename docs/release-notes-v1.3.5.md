# Observer v1.3.5 发布说明

- models.dev v1 与 v2 一样，导入文本 Token 价格时不把音频等额外费用计入，也不再因此拒绝整个模型的价格。设置页仍会提示未计入的费用。
- 修复 v1 长上下文计价优先级：已有 `cost.tiers` 时按其准确门槛计费，只有没有档位时才读取旧字段 `context_over_200k`。例如 `openai/gpt-6-luna` 在完整输入超过 272,000 token 时才使用长上下文费率。
- **使用 models.dev v1 的用户，升级后请在「设置 → 价格」点一次「立即刷新价格目录」。** 不用改模型映射，也不会重算已入库的历史费用。v2 的 Batch 兼容行为不变。
- CPA 最低版本、SDK、数据库格式和请求路由不变；无需迁移数据库。从 v1.3.0 或更早版本升级时，请先核对 [v1.3.1 说明](https://github.com/fengwk/cliproxyapi-observer/blob/v1.3.1/docs/release-notes-v1.3.1.md)。

提供 **Linux amd64、Linux arm64、macOS arm64** 三个平台的原生安装包，请用 `checksums.txt` 验证下载文件。
