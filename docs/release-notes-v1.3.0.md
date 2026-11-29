# Observer v1.3.0 发布说明

## 大请求体不再被反复复制

- v1.2.1 及更早版本在前端鉴权、before-auth、after-auth 三个钩子里都接收、复制并解码整份请求体，其中两个钩子根本不读它。64 MiB 的 Codex `/v1/responses` 请求下，CPA v8.1.8 的峰值内存因此比无插件时多出 6 到 9 倍请求体大小。
- 现在 Observer 自己不再整份复制请求体：三个同步钩子直接读取宿主缓冲区；原生 Key 的请求不读取请求体；Observer Key 只在配置了 requestBody 价格条件时才边解 Base64 边扫描 JSON，只在开启请求体采集时才解码一份不超过采集上限的副本，并直接保存这一份。
- 新增可选配置 `inspect_request_body`，默认 `true`，行为与 v1.2.1 相同。设为 `false` 时（CPA v8.0.44 起）宿主不再把请求体发给 before-auth。代价是 requestBody 价格条件无法求值，对应请求的费用记 0；请求体采集只保存请求头。不使用这两项功能时建议设为 `false`。
- 实测：CPA v8.1.8，64 MiB 请求，峰值内存相对无插件的增量，以请求体大小 N 计。

  | 配置 | 增量（原生 Key 与 Observer Key 相同） |
  | --- | --- |
  | v1.2.1 | 原生 Key +6.2N，Observer Key +7.7N |
  | v1.3.0 默认 | +0.8N 或 +1.9N，取决于宿主垃圾回收的时机 |
  | v1.3.0，`inspect_request_body: false` | 最大 +0.4N |

- 默认配置剩下的 +0.8N 或 +1.9N 是宿主为 before-auth 编码并复制请求体的开销，插件无法消除。
- 价格条件扫描的额外内存取决于请求体里最大的单个字符串，不取决于请求体总大小。24 MiB 的请求：1647 条小消息 +0.1N，6 张 4 MiB 内联图片 +1.1N，1 张 24 MiB 内联图片 +3.2N。超过 32 MiB 的请求体不会被扫描。

完整数据、各宿主版本的差异和复现方式见 [大请求体与内存](https://github.com/fengwk/cliproxyapi-observer/blob/v1.3.0/docs/request-body-memory.md)。

## 兼容与升级

- 延续 **schema3 / `observer_features=4`**。从 v1.x 升级无需重建数据库，不改历史费用。升级前请停流、正常停止 CPA，并备份整个数据目录和旧插件二进制。较早版本的数据库兼容和回退要求见 [v1.1.0 发布说明](https://github.com/fengwk/cliproxyapi-observer/blob/v1.1.0/docs/release-notes-v1.1.0.md)。
- SDK 仍锁定 **CLIProxyAPI/v8 v8.1.4**，HTTP 最低仍为 CPA **v8.0.30**。宿主报告 schema 6 时插件仍注册 schema 6；报告 schema ≥7 时注册 schema 7，并声明省略用不到的请求体。省略范围取决于宿主：CPA v8.0.44–v8.0.46 只省略 after-auth，v8.0.47 及以后另外省略前端鉴权。
- 压缩请求体：宿主 schema ≥8（CPA v8.0.47 起）不再把请求体发给前端鉴权，Observer Key 因此不再经过宿主在该环节隐含的“解压后 64 MiB”检查，与原生 Key 一样只受宿主 `server.max-request-body-bytes` 约束，该项默认不限制。需要上限的部署请显式设置它。
- 管理接口 `GET /health` 新增 `request_body_inspection` 和 `request_body_omission`。
- 不修改 CPA 核心，不替换原生 Key，也不改变路由或重试策略。安装或更新插件后刷新管理页面；发布不会自动部署。
