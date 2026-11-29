# Observer v1.3.1 发布说明

- 移除 `inspect_request_body`。如果 CPA 的 Observer 配置中写过此字段，**请在升级前删除该项**，无论取值是 `true` 还是 `false`。新版会将它作为未知字段拒绝。不曾配置过则无需改动。
- 请求体条件定价和采集不再受额外开关控制。条件定价仍按需流式读取，采集仍默认关闭；仅启用正文采集且未超限时才解码一份正文。原先设为 `false` 的部署，升级后会按现有价格规则和采集设置处理正文。
- 保留 v1.3.0 默认配置的内存优化：支持的 CPA 版本仍省略前端鉴权和 after-auth 的正文；before-auth 保留正文供计价和采集。详见[大请求体与内存](https://github.com/fengwk/cliproxyapi-observer/blob/v1.3.1/docs/request-body-memory.md)。
- `/health` 不再返回 `request_body_inspection`；`request_body_omission` 继续报告宿主能否同时省略前端鉴权和 after-auth 的正文。CPA 最低版本、数据库格式和历史账单不变。
