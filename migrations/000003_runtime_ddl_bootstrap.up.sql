-- Promote STABLE runtime DDL into migrations. Previously issued at request /
-- startup time by internal/middleware/auth.go, internal/skills/rag.go and
-- internal/knowledge/graph.go.
--
-- pg_trgm and skill_embeddings are already installed by 000001; 000002 adds
-- the content_text / updated_at columns that rag.go used to create at runtime.
-- Deliberately NOT included here: the HNSW / IVFFlat vector indexes. Those are
-- data-dependent (IVFFlat needs rows before building) and opclass-dependent,
-- so they remain runtime-controlled in internal/skills/rag.go.

-- internal/middleware/auth.go: indexed API key lookup.
ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS key_lookup VARCHAR(64);
CREATE INDEX IF NOT EXISTS idx_api_keys_key_lookup
    ON api_keys (key_lookup) WHERE key_lookup IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_api_keys_key_lookup_pending
    ON api_keys (is_active) WHERE key_lookup IS NULL;

-- internal/knowledge/graph.go: knowledge graph storage.
-- Types and operator classes are schema-qualified: 000001 installs the
-- extensions into the `extensions` schema, which is not on every session's
-- search_path.
CREATE TABLE IF NOT EXISTS kg_nodes (
    id TEXT PRIMARY KEY,
    type TEXT NOT NULL,
    name TEXT NOT NULL,
    project_id TEXT DEFAULT '',
    attributes JSONB DEFAULT '{}',
    embedding extensions.vector(1536),
    created_at TIMESTAMPTZ DEFAULT NOW(),
    updated_at TIMESTAMPTZ DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_kg_nodes_project ON kg_nodes (project_id);
CREATE INDEX IF NOT EXISTS idx_kg_nodes_type ON kg_nodes (type);
CREATE INDEX IF NOT EXISTS idx_kg_nodes_name ON kg_nodes USING gin (name extensions.gin_trgm_ops);

CREATE TABLE IF NOT EXISTS kg_edges (
    id SERIAL PRIMARY KEY,
    from_node TEXT NOT NULL,
    to_node TEXT NOT NULL,
    relation TEXT NOT NULL,
    confidence DOUBLE PRECISION DEFAULT 0.5,
    project_id TEXT DEFAULT '',
    created_at TIMESTAMPTZ DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_kg_edges_from ON kg_edges (from_node);
CREATE INDEX IF NOT EXISTS idx_kg_edges_to ON kg_edges (to_node);

CREATE TABLE IF NOT EXISTS kg_control_rules (
    id SERIAL PRIMARY KEY,
    entity TEXT NOT NULL,
    controls TEXT[] NOT NULL,
    severity TEXT DEFAULT 'medium',
    project_id TEXT DEFAULT ''
);
