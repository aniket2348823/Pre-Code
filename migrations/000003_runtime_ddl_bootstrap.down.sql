-- Reverse 000003. Data-dependent vector indexes are runtime-managed and are
-- intentionally not touched here.

DROP TABLE IF EXISTS kg_control_rules;
DROP TABLE IF EXISTS kg_edges;
DROP TABLE IF EXISTS kg_nodes;

DROP INDEX IF EXISTS idx_api_keys_key_lookup_pending;
DROP INDEX IF EXISTS idx_api_keys_key_lookup;
ALTER TABLE api_keys DROP COLUMN IF EXISTS key_lookup;
