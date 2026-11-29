# 大请求体与内存

CPA 把请求体编码成 Base64 JSON，经 cgo 交给每个要求收到它的插件钩子。
v1.2.1 及更早版本的 Observer 对前端鉴权、before-auth、after-auth 三个钩子都收整份请求体，
再复制并解码，而其中两个钩子根本不读它。64 MiB 请求下，CPA v8.1.8 的峰值内存因此比无插件时
多出约 6 到 9 倍请求体大小。

## 现在的行为

Observer 在宿主报告 schema ≥7 时注册 schema 7，并只为用不到的请求体声明省略。
宿主版本决定哪些钩子真的不再收到请求体：

| 宿主（报告的 schema） | 前端鉴权 | before-auth | after-auth |
| --- | --- | --- | --- |
| CPA v8.0.30–v8.0.43（6） | 收到 | 收到 | 收到 |
| CPA v8.0.44–v8.0.46（7） | 收到 | 收到 | **省略** |
| CPA v8.0.47 及以后（≥8） | **省略** | 收到 | **省略** |
| schema ≥7，且 `inspect_request_body: false` | 同所在版本 | **省略** | 同所在版本 |

无论宿主是否省略，Observer 自己都不为请求体做整份复制：

- 鉴权、before-auth、after-auth 直接读取宿主的请求缓冲区，调用返回前用完，不保留引用。
- 原生 Key 的请求不读取请求体。自有 Key 的请求先只计算长度，再按功能取用：
  - requestBody 价格条件（上限 32 MiB）：从宿主缓冲区一边解 Base64 一边扫描 JSON，
    只持有正在读的那个值，不解出完整请求体。
  - `headers_and_body` 采集（上限是采集设置里的单条请求体上限）：只对不超过上限的请求体复制一份，
    这份就是要保存的内容，复制量由上限限定。
- 超过上限的请求体不读取，仍按原始大小记录；超过采集上限时状态与以前一样是“过大未保存”。

剩下的两次整份复制都在宿主：为 before-auth 把请求体编码成 Base64 JSON（约 1.33 倍），
再复制到交给插件的缓冲区。原生 Key 的请求同样经过这一步，插件改不了。
CPA 另有一条不经过 Base64 的原始请求体通道（`request.patch_body_before`，宿主 schema ≥8），
但它只传请求体，不带请求 ID 和 Key，Observer 无法把请求体对应到具体的 Key 和请求，
所以不能用于定价和采集。

## `inspect_request_body`

```yaml
plugins:
  configs:
    cliproxyapi-observer:
      inspect_request_body: false   # 可选，默认 true
```

默认 `true`，行为与 v1.2.1 相同。设为 `false` 时（schema ≥7 宿主）宿主不再把请求体发给
before-auth，对原生 Key 和 Observer Key 都一样。代价是两项功能失去输入：

- **requestBody 价格条件**无法求值，结果为未知。与正文缺失时相同，依赖这类条件的模型，
  本次费用记为 0。
- **请求体采集**只保存请求头，请求体显示“采集未开启”。

不使用这两项功能时可以放心关闭。使用 requestBody 价格条件时不要关闭，否则这些请求的费用会少记。
管理接口 `GET /health` 的 `request_body_inspection` 显示当前取值；`request_body_omission`
为 true 表示宿主是 schema ≥8，上表中的省略全部生效。修改该项后重新加载插件配置生效。

## 压缩请求体

v1.2.1 在前端鉴权时让宿主先解压请求体，解压后超过 64 MiB 的 Observer Key 请求直接返回 413；
原生 Key 没有这道检查。前端鉴权省略请求体后（宿主 schema ≥8），这一步不再发生，
Observer Key 与原生 Key 一样只受宿主 `server.max-request-body-bytes` 约束。该限制对解压后的大小生效，
默认不限制。需要上限的部署请显式设置它。集成测试 `TestCompressedBodyLimitCoversObserverKeys`
在真实宿主上验证设置后两种 Key 都返回 413。

## 实测

条件：CPA v8.1.8（`dbe641f`），合成的 64 MiB Codex `/v1/responses` 请求（67,116,625 字节），
本地 mock 上游，每个样本一个新进程；指标是请求后的 `VmHWM` 减请求前的 `VmRSS`，
单位为请求体大小 N 的倍数。

| 配置 | 样本数 | 最小 | 中位 | 最大 |
| --- | --- | --- | --- | --- |
| 无插件 | 10 | 6.05 | 6.09 | 6.15 |
| v1.2.1，原生 Key | 5 | 12.27 | 12.33 | 12.91 |
| v1.2.1，Observer Key | 5 | 13.32 | 13.78 | 15.55 |
| 本版默认，原生 Key | 10 | 6.86 | 6.93 | 8.02 |
| 本版默认，Observer Key | 10 | 6.90 | 7.96 | 7.99 |
| 本版 `inspect_request_body: false`，原生 Key | 10 | 6.05 | 6.11 | 6.52 |
| 本版 `inspect_request_body: false`，Observer Key | 10 | 6.09 | 6.14 | 6.52 |

默认配置下，相对无插件多出的峰值只有两种取值：约 +0.8N 或约 +1.9N。取值由宿主垃圾回收的时机决定，
各批样本中出现 +1.9N 的比例在 20% 到 60% 之间。把 before-auth 的处理换成不读取请求的空实现，
分布完全相同，所以这部分开销在宿主一侧。关闭 `inspect_request_body` 后最大只多 +0.43N。

开启请求体功能时，请求体不超过 32 MiB 才会被读取。下面用 24 MiB 的请求（25,168,450 字节，1647 条消息）
对比，每组 8 个样本：

| 配置 | 最小 | 中位 | 最大 |
| --- | --- | --- | --- |
| 无插件 | 5.30 | 6.29 | 6.33 |
| 本版默认（没有功能读取请求体） | 6.04 | 6.12 | 6.23 |
| 本版，价格条件 | 6.14 | 6.23 | 6.31 |
| 本版，价格条件和 JSON 正文采集 | 6.22 | 6.30 | 6.34 |
| 先解出完整请求体再扫描（本版的前一个实现），价格条件 | 7.99 | 8.11 | 8.17 |

流式扫描让价格条件不再额外占用峰值内存；先解出完整请求体的做法会多出约 +1.8N。
JSON 正文采集只复制不超过采集上限（默认 1 MiB）的请求体，所以这组 24 MiB 请求没有复制。
请求体字段放在 24 MiB 请求体的最末尾，也能得到正确费用（有覆盖价 31 微美元，无覆盖价 11 微美元）。

## 回归检查

- `internal/plugin` 的 `TestLargeUnusedBodiesAreNotCopied` 精确统计插件自己的分配量：
  4 MiB 的请求体经过鉴权和拦截后，插件分配不得超过 512 KiB。`TestBorrowedRequestsAreNotRetained`
  在调用后覆写宿主缓冲区，确认插件没有保留引用。
- `TestLazyBodyReaderDoesNotCopyThePayload` 确认流式读取 8 MiB 请求体只分配很小的固定缓冲，
  `TestOwnedBodyIsPreparedOnlyWhenUsable` 确认价格条件只拿到流、不产生复制，复制只发生在采集上限以内。
  `internal/pricing` 的 `TestSnapshotConditionsFromMatchesBytes` 保证流式扫描与整份扫描结果一致，
  读取失败时所有条件都是未知。
- `TestRequestBodyConditionOnLargeBodyThroughRealHost` 在真实宿主上，用约 6 MiB、字段在最末尾的请求体
  验证价格条件的结果。
- `tests/integration` 的 `TestObserverAddsLittlePeakMemoryForLargeRequests` 在真实宿主上比较
  峰值内存，宿主 schema 低于 8 时跳过。设置 `CPA_EXPECT_REQUEST_BODY_OMISSION=true`
  可以要求宿主必须按 schema ≥8 处理，避免静默跳过。
