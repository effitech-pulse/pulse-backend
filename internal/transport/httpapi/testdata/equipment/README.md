# Frozen HTTP contract examples

Each reader (`upload`, `manual`, `file`, `cohort`) has `norm` and `insufficient`
examples carrying a separately valid insulation ALARM. Rule evidence originates
from the fixed synthetic stand's real typed norm result. Wrapper IDs, input
snapshot namespaces, and the insufficient verdict are explicit test fixtures,
not new ML inference or a claim that the actual 48-case probe returned insufficient.

Canonical CSV file/cohort fixtures use `identity.input_kind=canonical_csv` and
an input snapshot ID; their `provenance.input_kind` retains `uploaded_file` or
`cohort_snapshot`. Output snapshot IDs are separate. The binary view must ignore
risk/timeline/counts on insufficient even while rendering valid diagnostics.

`query-export.json` is a real HTTP request receipt: POST path + closed JSON body,
using `table_query` with `diagnostics IN attention` and registered export columns.
Authorization is supplied by the caller's current session. Tests exercise the
actual HTTP decoder and serializer. All examples are standalone checkout files.
