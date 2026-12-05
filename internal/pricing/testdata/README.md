# Fixed catalog extract

`models.dev.sample.json` is a hand-extracted subset of the fixed public catalog
used by the design regression sample. Source: `https://models.dev/api.json`,
SHA-256 `8700799debe7b107f438bcc77305847333b6eb232274bb43d4b285b2b0dbca41`
(232 providers, 9103 models at extraction time).

Only the providers/models needed by the ten names in the design are copied,
with their original `cost`, nested `tiers`, `context_over_200k` and
`canonical_model_id` values. The `grok-4.7` evidence includes exact entries
from `xai`, `opencode-go`, `opencode`, `aihubmix`, `302ai` and `requesty`; their
differing complete rates (including `cache_write`) are asserted in the tests. Provider `fixture` contains synthetic entries that
exercise partial rates, explicit zero, an unsupported tier type, and the legacy
`context_over_200k` fallback and precedence. The multi-megabyte upstream file
is not committed.

`models.dev.v1.projection.json` keeps the original cost objects and canonical
IDs for `openai/gpt-6-luna` and `google/gemini-3.8-flash` from the v1 catalog
inspected on 2026-12-05 UTC (catalog SHA-256
`d52cbd16cc96e3888d36033ff07ef55b28f1b79ac3a807ec31efa6abb7d88eab`). It checks
that the exact 272k context tier takes precedence over its legacy alias and
that audio pricing doesn't block the Gemini text rates.

`models.dev.v2.sample.json` is a hand-extracted subset of
`https://models.dev/experimental/v2.0/api.json`. It keeps the real v2 shapes
needed by the adapter regression tests: `cost.text.input/output`, field-wise
`overrides`, TTL cache writes (`5m`/`1h`), scalar and object `multipliers`,
`canonical_id`, and conditions using `context`, `service_tier`, `date`,
`utc_days` and `utc_hours`. The `region-only` multiplier is ignored as a
complete rule and must leave its base rates usable; a `unit: "character"` price
must still be rejected rather than treated as a per-token price. Provider/model
names are retained only for this small local fixture; tests never contact the
network.

`models.dev.v2.gemini.json` retains the complete `cost` objects and canonical IDs
of `google/gemini-3.8-flash` and `google-vertex/gemini-3.8-flash` from the v2
catalog inspected on 2026-10-23 (catalog SHA-256
`ed982576921d90863842ff0fda7f611a6a792d6cc21b596b926d7b38f7dc9bff`).
It covers excluded `web_search` fees, scalar `factor.text`, tier/date
multipliers, and the Vertex region multiplier that is ignored while its other
three multipliers and prices remain usable.

`models.dev.v2.anthropic.json` retains the `claude-opus-5-5` cost object from
the v2 catalog inspected on 2026-10-30 (catalog SHA-256
`800a7973e97258e2afd1943ad78beaa32f9932c5f35be1e753e8189960804972`). It fixes
the base input/output/cache rates, `5m`/`1h` cache-write prices, the fast
service-tier multiplier and the `region: "us"` multiplier used to verify that
only the region-gated rule is omitted.

`models.dev.v2.openai.json` retains `openai/gpt-6-luna`'s canonical ID and cost
object from the v2 catalog inspected on 2026-12-05 (catalog SHA-256
`8b6f17413fc82b56e3dedd9c9cbe6bf2a222c5d627e406b9ef74b72414907fa7`). It covers
importing the 272k context boundary, TTL cache prices and service tiers without
charging an inapplicable Batch discount on an ordinary request.
