-- Migration 002: backfill namespace_policies from `_meta` writes.
-- Namespace create/update transactions are ordinary application transactions that write the
-- serialized namespace policy to the reserved `_meta` namespace (key = namespace id). Older
-- explorer versions stored them only in tx_read_writes. This rebuilds the missing
-- namespace_policies rows without re-streaming blocks from the sidecar.
--
-- Mirrors the parser (pkg/parser extractMetaPolicies):
--   * only COMMITTED transactions,
--   * only non-empty values (an empty value is a delete),
--   * version = read_version + 1 for an update, 0 for a creation (read_version IS NULL),
--   * policy JSON shape {"policy_bytes":"<base64>"}.
-- The committer rejects blind writes on `_meta`, so tx_blind_writes is not considered.
-- Existing rows are left untouched (ON CONFLICT DO NOTHING). On a fresh install the
-- source tables are empty and this is a no-op.

INSERT INTO namespace_policies (namespace, version, policy)
SELECT encode(rw.key, 'escape'),
       COALESCE(rw.read_version + 1, 0),
       jsonb_build_object('policy_bytes', replace(encode(rw.value, 'base64'), E'\n', ''))
FROM tx_read_writes rw
JOIN transactions t ON t.block_num = rw.block_num AND t.tx_num = rw.tx_num
WHERE rw.ns_id = '_meta'
  AND t.validation_code = 'COMMITTED'
  AND rw.value IS NOT NULL
  AND length(rw.value) > 0
ON CONFLICT (namespace, version) DO NOTHING;
