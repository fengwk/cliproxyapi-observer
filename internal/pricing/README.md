# Pricing snapshot, preview and quote semantics

For management UI consumers, `Snapshot.Prices` lists baseline manual/automatic
prices for observed model/provider identities, plus unobserved manual entries.
An observed entry keeps its full requested model name and optional `provider`;
sort by model then provider to distinguish provider-specific rates.
`source: "unpriced"` means the cost is zero because no unambiguous price
exists; `reason` and `candidates` explain why and never imply an invented rate.

Snapshots are **not conditional-rule previews**: there is no prompt token count
or execution time in a snapshot. In particular, a rule-only model may appear
unpriced in the baseline even though a matching execution is priced by its rule.
The UI should explain this and show rules separately, not present the snapshot
as the final execution price. Only `Quote` applies ordered rule conditions,
using UTC time and full prompt tokens (`input + cache_read + cache_write`).

## One resolver

`Preview`, `Quote` and `Snapshot` share the same identity resolver. Precedence
is: first matching conditional rule (quote only), complete-model manual price,
administrator mapping, trusted provider plus exact catalog ID, verified public
namespace, same-provider canonical evidence, then provider-less exact identity.
`manual` still wins for every provider; a manual zero is a real override.

`Config.Mappings` has `{model, provider, catalog_model}`. `model` is the complete
public model ID. A mapping affects accounting identity only, never request
routing. A valid mapping that no longer names an exact catalog entry returns
`source: "unpriced"` with `reason: "mapping_missing"`; it does not fall back to a
similar name or another channel.

Only the verified outer namespaces `commandcode/` and `opencode-go/` are
removed, and only when no exact provider identity matched first. The remaining
inner path, letter case, dates, version suffixes and `:free` are preserved.
There is no generic "remove the first slash" or alias normalization. A trusted
provider that disagrees with the namespace produces a `provider_conflict`, not
an arbitrary selection. `owned_by` is not a billing provider.

A trusted provider is a channel boundary: if that channel has neither an exact
entry nor same-channel canonical evidence, another channel's identically named
model is only a candidate, never an automatic price. Provider-less exact
fallback (unique or complete-rate-consistent) is valid only when the request
did not supply a provider. If a known namespace and a different trusted
provider both appear, they conflict even when the full public model exists
under the wrong provider.

A canonical relationship is catalog evidence, not a channel price. It may be
used only inside the same trusted provider and never substitutes a distinct
`-free`/`:free`/`-paid`/`:paid` pricing variant. Without a trusted provider,
canonical aliases are returned as candidates only. Different exact channels
with different complete rates produce `reason: "ambiguous"` and a bounded,
sorted `candidates` list.

## Missing rates and explicit zero

`missing_rates` names rate fields the catalog did not publish; an explicit zero
is not missing and must render as `0`, while a missing value must render as `—`.
If a non-zero token bucket needs a missing rate, the quote becomes
`source: "unpriced"`, `cost_micro_usd: 0`, `reason: "missing_rates"` and lists
the required fields. A missing rate for an unused bucket does not block a quote.
No missing rate is ever invented or replaced by zero.

Automatic rates remain decimal USD per million converted exactly to integer
micro-USD, rounding fractional micro-USD upward once after the whole execution.
Audio rates are outside this API; configure an explicit manual price/rule when
they matter.

## models.dev v1 catalog pricing

Like v2, v1 imports text-token rates and reports excluded fees. Extra cost
fields at the base or tier level do not invalidate the text price.
`cost.tiers` remains strict about tier metadata and text rates: every tier
must supply valid input and output rates and a distinct, positive `context`
threshold. Tiers apply in ascending order to the complete prompt size; base
rates apply through the first threshold. A malformed tier table makes the
price unusable instead of silently flattening it to the base rate.

`context_over_200k` is a legacy fallback used only when no explicit tier
exists. models.dev also emits that field for a single tier above 200,000;
adding it as a second tier would start the higher rate too early. Preview
and Snapshot show base rates and the imported rules, not a hypothetical quote.

## Request-body conditions

A manual override or multiplier may include:

```json
{"requestBody": {"path": "/speed", "equals": "fast"}}
```

`path` is a bounded RFC 6901 JSON Pointer (nonempty, leading `/`, only `~0`/`~1`
escapes, at most 512 UTF-8 bytes and 16 segments). `equals` accepts only a JSON
string, number, boolean or explicit `null`; `"2"` never equals `2`. Numbers use
exact decimal comparison and canonicalization (`2 = 2.0`), with at most 64
significant digits and normalized scale from -18 to 18. No binary float
comparison is used. Objects, arrays and unknown fields are rejected.

Only manual prices participate. The engine snapshots configured manual leaves
against the transient pre-protocol-translation `request.intercept_before` body:
at most 128 unique conditions, 32MiB JSON and nesting 64. The snapshot retains
only `SHA256(path NUL type NUL canonicalValue) -> bool`, never a request value
or body. A missing path, non-scalar actual value or traversal through a scalar
is known false; explicit `null` only matches a present null. Missing/invalid/
oversized bodies, missing Key+Trace admission correlation, restart, expiry or
overflow make the leaf unknown. The existing all/any/not short circuit is
unchanged, and `NOT unknown` remains unknown.

Admission and usage IDs differ. The engine associates facts by Key+Trace in a
bounded in-memory map, retains them briefly after completion, treats a distinct
admission reusing the same Key+Trace as ambiguous, and rejects a delayed usage
whose `RequestedAt` predates the immutable admission start. Missing facts produce
the normal zero-cost `missing_facts` quote; they never gate authentication,
permissions, quota or concurrency. Stored quotes/history are not repriced.

The request field is client-controlled and can be used to select a lower price.
The UI uses `JSON.rawJSON` and `JSON.parse` reviver `context.source` so exact
numbers never pass through JavaScript Number; a browser without those APIs must
explicitly refuse to load or save numeric conditions.

## models.dev v2 catalog pricing

Import only the text-token cost dimensions. Extra cost dimensions and
non-text factors are not billed or used to decide whether a text quote has
all its facts. As specified by v2, an unrecognized field anywhere in a price
rule's `when` tree drops the **entire** override or multiplier, never just
one predicate. For example, a Batch discount cannot affect ordinary requests.
The definition keeps the base rates and usable rules in their original order.
`catalog_rule_ignored` warns that a skipped rule may change the upstream
charge. Known but malformed text pricing data is still rejected.

### Region-gated multipliers

The public v2 catalog sometimes gates a multiplier on the upstream region.
Observer has no runtime region fact, so at import a multiplier whose complete
condition tree contains a valid `region` `equals`/`in` leaf is omitted as one
whole rule. The condition tree and factor are still parsed with the normal
depth, node, list and factor-range checks; malformed recognized conditions,
invalid text factors and region conditions in text price overrides still
reject the model price. Other multipliers keep their order and
source-index IDs, and base, TTL and override rates are unchanged. Such a price
is still supported and carries `region_multiplier_ignored`; the UI must warn
that measured cost and quota deductions may stay below the actual upstream
charge without disabling the candidate. This import exception adds no runtime
condition field, request fact or schema, and does not change the service-tier
("fast") fact requirement: callers must still supply the final tier exactly as
before. Manual precedence and previously stored quotes/accounting are
unchanged. Refresh the catalog after upgrading so imported definitions reflect
this behavior.

## Diagnostics

`Price`, `PreviewPrice` and `Quote` expose optional:

- `reason`: `manual`, `rule`, `auto_disabled`, `catalog_unavailable`,
  `not_found`, `ambiguous`, `provider_conflict`, `mapping_missing`,
  `tiers_unsupported`, `context_tiers`, `missing_rates`, or `variant_only`.
- `match`: `manual`, `rule`, `mapping`, `provider`, `namespace`, `canonical`,
  `exact`, `ambiguous`, or `none`.
- `catalog_provider`, `catalog_model`, `catalog_time`: the catalog evidence
  used (time is the last successful catalog generation).
- `missing_rates` and bounded `candidates`.

Diagnostics describe an immutable quote; later catalog or configuration changes
never reprice a stored quote. A failed refresh keeps the last valid catalog and
reports `Snapshot.Error`; a failed cache write is also visible while the freshly
loaded memory catalog remains usable. Old disk caches without the new optional
fields remain readable.
