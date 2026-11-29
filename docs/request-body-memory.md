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

无论宿主是否省略，Observer 都不会为接收请求或计算价格复制整份请求体。只有采集开启且正文未超限时，才解码一份：

- 鉴权、before-auth、after-auth 直接读取宿主的请求缓冲区，调用返回前用完，不保留引用。
- 原生 Key 的请求不读取请求体。自有 Key 的请求先只计算长度，再按功能取用：
  - requestBody 价格条件（上限 32 MiB）：从宿主缓冲区一边解 Base64 一边扫描 JSON，
    只持有正在读的那个值，不解出完整请求体。额外内存取决于请求体里最大的单个字符串，见下文实测。
  - `headers_and_body` 采集（上限是采集设置里的单条请求体上限，最大 8 MiB）：只对不超过上限的请求体
    解码一份，采集直接保存这一份，不再复制第二次。
- 超过上限的请求体不读取，仍按原始大小记录；超过采集上限时状态与以前一样是“过大未保存”。

支持这两项省略的宿主只需为 before-auth 把请求体编码成 Base64 JSON（约 1.33 倍），
再复制到交给插件的缓冲区。原生 Key 的请求同样经过这一步，插件改不了。
CPA 另有一条不经过 Base64 的原始请求体通道（`request.patch_body_before`，宿主 schema ≥8），
但它只传请求体，不带请求 ID 和 Key，Observer 无法把请求体对应到具体的 Key 和请求，
所以不能用于定价和采集。

管理接口 `GET /health` 的 `request_body_omission` 为 `true` 表示宿主同时省略前端鉴权和
`after-auth` 的请求体；before-auth 不受影响。

## 压缩请求体

v1.2.1 在前端鉴权时让宿主先解压请求体，解压后超过 64 MiB 的 Observer Key 请求直接返回 413；
原生 Key 没有这道检查。前端鉴权省略请求体后（宿主 schema ≥8），这一步不再发生，
Observer Key 与原生 Key 一样只受宿主 `server.max-request-body-bytes` 约束。该限制对解压后的大小生效，
默认不限制。需要上限的部署请显式设置它。集成测试 `TestCompressedBodyLimitCoversObserverKeys`
在真实宿主上验证设置后两种 Key 都返回 413。

## v1.3.0 默认路径实测

条件：CPA v8.1.8（`dbe641f`），合成的 64 MiB Codex `/v1/responses` 请求（67,116,625 字节），
本地 mock 上游，每个样本一个新进程；指标是请求后的 `VmHWM` 减请求前的 `VmRSS`，
单位为请求体大小 N 的倍数。

| 配置 | 样本数 | 最小 | 中位 | 最大 |
| --- | --- | --- | --- | --- |
| 无插件 | 10 | 6.05 | 6.09 | 6.15 |
| v1.2.1，原生 Key | 5 | 12.27 | 12.33 | 12.91 |
| v1.2.1，Observer Key | 5 | 13.32 | 13.78 | 15.55 |
| v1.3.0 默认，原生 Key | 10 | 6.86 | 6.93 | 8.02 |
| v1.3.0 默认，Observer Key | 10 | 6.90 | 7.96 | 7.99 |

这组实测相对无插件多出约 +0.8N 或 +1.9N，取决于宿主垃圾回收的时机。把 before-auth 的处理
换成不读取请求的空实现，分布仍相同，所以这部分开销在宿主一侧。v1.3.1 沿用 v1.3.0 的默认路径。

开启请求体功能时，请求体不超过 32 MiB 才会被读取。下面用 24 MiB 的请求（25,168,450 字节，1647 条消息）
对比，每组 8 个样本：

| 配置 | 最小 | 中位 | 最大 |
| --- | --- | --- | --- |
| 无插件 | 5.30 | 6.29 | 6.33 |
| v1.3.0（没有功能读取请求体） | 6.04 | 6.12 | 6.23 |
| v1.3.0，价格条件 | 6.14 | 6.23 | 6.31 |
| v1.3.0，价格条件和 JSON 正文采集 | 6.22 | 6.30 | 6.34 |
| 先解出完整请求体再扫描，价格条件 | 7.99 | 8.11 | 8.17 |

流式扫描让这种请求体的价格条件不再额外占用峰值内存；先解出完整请求体的做法会多出约 +1.8N。
JSON 正文采集只复制不超过采集上限（默认 1 MiB）的请求体，所以这组 24 MiB 请求没有复制。
请求体字段放在 24 MiB 请求体的最末尾，也能得到正确费用（有覆盖价 31 微美元，无覆盖价 11 微美元）。

价格条件的额外内存取决于请求体里最大的单个字符串，与请求体总大小无关：JSON 解码器必须把一个字符串
整个缓冲后才能处理它。下面三个请求体同样是 24 MiB，每组 6 个样本，取中位数：

| 请求体 | 无插件 | v1.3.0，不读取请求体 | v1.3.0，价格条件 | 价格条件多出 |
| --- | --- | --- | --- | --- |
| 1647 条小消息 | 6.29 | 6.12 | 6.23 | +0.1N |
| 6 张 4 MiB 内联图片 | 5.69 | 6.25 | 7.39 | +1.1N |
| 1 张 24 MiB 内联图片 | 7.25 | 7.92 | 11.17 | +3.2N |

v1.2.1 用同一个解码器扫描同样的字符串，并且还要先解码出完整请求体，不会比这里更省。
使用 requestBody 价格条件且请求中带有大图片时，要为扫描长字符串预留内存。超过 32 MiB 的请求体不会被扫描。

## 回归检查

- `internal/plugin` 的 `TestLargeUnusedBodiesAreNotCopied` 精确统计插件自己的分配量：
  4 MiB 的请求体经过鉴权和拦截后，插件分配不得超过 512 KiB。`TestBorrowedRequestsAreNotRetained`
  在调用后覆写宿主缓冲区，确认插件没有保留引用。
- `TestLazyBodyReaderDoesNotCopyThePayload` 确认流式读取 8 MiB 请求体只分配很小的固定缓冲，
  `TestOwnedBodyIsPreparedOnlyWhenUsable` 确认价格条件只拿到流、不产生复制，复制只发生在采集上限以内。
  `internal/pricing` 的 `TestSnapshotConditionsFromMatchesBytes` 保证流式扫描与整份扫描结果一致，
  读取失败时所有条件都是未知。
- `internal/engine` 的 `TestCaptureCopiesBodyOnlyWhenNotOwned` 确认采集直接保存调用方交出的副本，
  其他调用方仍然得到自己缓冲区的拷贝。
- `TestRequestBodyConditionOnLargeBodyThroughRealHost` 在真实宿主上，用约 6 MiB、字段在最末尾的请求体
  验证价格条件的结果。
- `tests/integration` 的 `TestObserverAddsLittlePeakMemoryForLargeRequests` 在真实宿主上比较
  峰值内存，宿主 schema 低于 8 时跳过。设置 `CPA_EXPECT_REQUEST_BODY_OMISSION=true`
  可以要求宿主必须按 schema ≥8 处理，避免静默跳过。
