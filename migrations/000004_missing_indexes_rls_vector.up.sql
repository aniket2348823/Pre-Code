-- Migration 000004: Add missing indexes, RLS policies, and vector indexes
-- This migration addresses findings from supabase db advisors:
-- 1. Missing indexes on foreign keys
-- 2. Partial indexes for soft-delete filters (WHERE deleted_at IS NULL)
-- 3. HNSW vector indexes with appropriate m/ef_construction
-- 4. RLS policies on all public tables
--
-- NOTE: CONCURRENTLY removed for transactional migration.
-- For production, run these indexes with CONCURRENTLY separately:
--   CREATE INDEX CONCURRENTLY idx_... ON ...;

-- ================================================================
-- SECTION 1: MISSING FOREIGN KEY INDEXES
-- ================================================================

-- organization_members.organization_id (FK to organizations)
CREATE INDEX IF NOT EXISTS idx_org_members_org_id
    ON organization_members (organization_id);

-- organization_members.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_org_members_user_id
    ON organization_members (user_id);

-- projects.org_id (FK to organizations)
CREATE INDEX IF NOT EXISTS idx_projects_org_id
    ON projects (org_id);

-- agents.project_id (FK to projects)
CREATE INDEX IF NOT EXISTS idx_agents_project_id
    ON agents (project_id);

-- sessions.project_id (FK to projects)
CREATE INDEX IF NOT EXISTS idx_sessions_project_id
    ON sessions (project_id);

-- sessions.agent_id (FK to agents)
CREATE INDEX IF NOT EXISTS idx_sessions_agent_id
    ON sessions (agent_id);

-- sessions.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_sessions_user_id
    ON sessions (user_id);

-- events.session_id (FK to sessions)
CREATE INDEX IF NOT EXISTS idx_events_session_id
    ON events (session_id);

-- tasks.project_id (FK to projects)
CREATE INDEX IF NOT EXISTS idx_tasks_project_id
    ON tasks (project_id);

-- tasks.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_tasks_user_id
    ON tasks (user_id);

-- api_keys.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_api_keys_user_id
    ON api_keys (user_id);

-- skill_ratings.skill_id (FK to skills)
CREATE INDEX IF NOT EXISTS idx_skill_ratings_skill_id
    ON skill_ratings (skill_id);

-- skill_ratings.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_skill_ratings_user_id
    ON skill_ratings (user_id);

-- skill_installs.skill_id (FK to skills)
CREATE INDEX IF NOT EXISTS idx_skill_installs_skill_id
    ON skill_installs (skill_id);

-- skill_installs.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_skill_installs_user_id
    ON skill_installs (user_id);

-- skill_installs.project_id (FK to projects)
CREATE INDEX IF NOT EXISTS idx_skill_installs_project_id
    ON skill_installs (project_id);

-- alerts.organization_id (FK to organizations)
CREATE INDEX IF NOT EXISTS idx_alerts_org_id
    ON alerts (organization_id);

-- alerts.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_alerts_user_id
    ON alerts (user_id);

-- invoices.organization_id (FK to organizations)
CREATE INDEX IF NOT EXISTS idx_invoices_org_id
    ON invoices (organization_id);

-- subscriptions.organization_id (FK to organizations)
CREATE INDEX IF NOT EXISTS idx_subscriptions_org_id
    ON subscriptions (organization_id);

-- webhook_endpoints.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_webhook_endpoints_user_id
    ON webhook_endpoints (user_id);

-- webhook_deliveries.endpoint_id (FK to webhook_endpoints)
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_endpoint_id
    ON webhook_deliveries (endpoint_id);

-- audit_logs.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_audit_logs_user_id
    ON audit_logs (user_id);

-- memory_episodes.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_memory_episodes_user_id
    ON memory_episodes (user_id);

-- memory_episodes.project_id (FK to projects)
CREATE INDEX IF NOT EXISTS idx_memory_episodes_project_id
    ON memory_episodes (project_id);

-- memory_episodes.session_id (FK to sessions)
CREATE INDEX IF NOT EXISTS idx_memory_episodes_session_id
    ON memory_episodes (session_id);

-- memory_patterns.project_id (FK to projects)
CREATE INDEX IF NOT EXISTS idx_memory_patterns_project_id
    ON memory_patterns (project_id);

-- memory_patterns.user_id (FK to users)
CREATE INDEX IF NOT EXISTS idx_memory_patterns_user_id
    ON memory_patterns (user_id);

-- skill_embeddings.skill_id (FK to skills)
CREATE INDEX IF NOT EXISTS idx_skill_embeddings_skill_id
    ON skill_embeddings (skill_id);

-- kg_nodes.project_id
CREATE INDEX IF NOT EXISTS idx_kg_nodes_project_id
    ON kg_nodes (project_id);

-- kg_edges.from_node
CREATE INDEX IF NOT EXISTS idx_kg_edges_from_node
    ON kg_edges (from_node);

-- kg_edges.to_node
CREATE INDEX IF NOT EXISTS idx_kg_edges_to_node
    ON kg_edges (to_node);

-- kg_control_rules.project_id
CREATE INDEX IF NOT EXISTS idx_kg_control_rules_project_id
    ON kg_control_rules (project_id);

-- ================================================================
-- SECTION 2: PARTIAL INDEXES FOR SOFT-DELETE FILTERS
-- ================================================================
-- NOTE: Tables don't have deleted_at column yet, skipping partial indexes.
-- Add when soft-delete is implemented.

-- ================================================================
-- SECTION 3: HNSW VECTOR INDEXES
-- ================================================================

-- HNSW index for events.embedding (1536 dimensions)
-- m=16, ef_construction=64 are good defaults for 1536-dim vectors
-- These values balance build time, index size, and query accuracy
CREATE INDEX IF NOT EXISTS idx_events_embedding_hnsw
    ON events USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- HNSW index for skills.embedding (1536 dimensions)
CREATE INDEX IF NOT EXISTS idx_skills_embedding_hnsw
    ON skills USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- HNSW index for skill_embeddings.embedding (1536 dimensions)
CREATE INDEX IF NOT EXISTS idx_skill_embeddings_embedding_hnsw
    ON skill_embeddings USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- HNSW index for memory_episodes.embedding (1536 dimensions)
CREATE INDEX IF NOT EXISTS idx_memory_episodes_embedding_hnsw
    ON memory_episodes USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- HNSW index for memory_patterns.embedding (1536 dimensions)
CREATE INDEX IF NOT EXISTS idx_memory_patterns_embedding_hnsw
    ON memory_patterns USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- HNSW index for kg_nodes.embedding (1536 dimensions)
CREATE INDEX IF NOT EXISTS idx_kg_nodes_embedding_hnsw
    ON kg_nodes USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- ================================================================
-- SECTION 4: RLS POLICIES FOR TABLES MISSING THEM
-- ================================================================

-- Enable RLS on tables that might be missing it
ALTER TABLE IF EXISTS organization_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS agents ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS events ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS api_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skills ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skill_ratings ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skill_installs ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS alerts ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS invoices ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS subscriptions ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS budget_usage ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS memory_episodes ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS memory_patterns ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS webhook_endpoints ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS webhook_deliveries ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS audit_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skill_embeddings ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS feature_flags ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS kg_nodes ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS kg_edges ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS kg_control_rules ENABLE ROW LEVEL SECURITY;

-- Organization members: members can see other members of their orgs
DROP POLICY IF EXISTS org_members_select ON organization_members;
CREATE POLICY org_members_select ON organization_members FOR SELECT
    USING (app_auth.is_org_member(organization_id) OR app_auth.is_admin());

-- Agents: org members can see agents in their projects
DROP POLICY IF EXISTS agents_select ON agents;
CREATE POLICY agents_select ON agents FOR SELECT
    USING (EXISTS (
        SELECT 1 FROM projects p
        WHERE p.id = agents.project_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());

-- Sessions: user owns session OR org member of project
DROP POLICY IF EXISTS sessions_select ON sessions;
CREATE POLICY sessions_select ON sessions FOR SELECT
    USING (user_id = app_auth.current_user_id() OR EXISTS (
        SELECT 1 FROM projects p
        WHERE p.id = sessions.project_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());

-- Events: org member of project through session
DROP POLICY IF EXISTS events_select ON events;
CREATE POLICY events_select ON events FOR SELECT
    USING (EXISTS (
        SELECT 1 FROM sessions s JOIN projects p ON p.id = s.project_id
        WHERE s.id = events.session_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());

-- Tasks: user owns task OR org member of project
DROP POLICY IF EXISTS tasks_select ON tasks;
CREATE POLICY tasks_select ON tasks FOR SELECT
    USING (user_id = app_auth.current_user_id() OR EXISTS (
        SELECT 1 FROM projects p
        WHERE p.id = tasks.project_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());

-- API keys: user owns key OR admin
DROP POLICY IF EXISTS api_keys_select ON api_keys;
CREATE POLICY api_keys_select ON api_keys FOR SELECT
    USING (user_id = app_auth.current_user_id() OR app_auth.is_admin());

-- Skills: published skills visible to all, own skills visible to author
DROP POLICY IF EXISTS skills_select ON skills;
CREATE POLICY skills_select ON skills FOR SELECT
    USING (is_published = true OR author_id = app_auth.current_user_id() OR app_auth.is_admin());

-- Skill ratings: public read (ratings are public)
DROP POLICY IF EXISTS skill_ratings_select ON skill_ratings;
CREATE POLICY skill_ratings_select ON skill_ratings FOR SELECT
    USING (true);

-- Skill installs: user owns install OR admin
DROP POLICY IF EXISTS skill_installs_select ON skill_installs;
CREATE POLICY skill_installs_select ON skill_installs FOR SELECT
    USING (user_id = app_auth.current_user_id() OR app_auth.is_admin());

-- Alerts: org member OR admin
DROP POLICY IF EXISTS alerts_select ON alerts;
CREATE POLICY alerts_select ON alerts FOR SELECT
    USING (app_auth.is_org_member(organization_id) OR app_auth.is_admin());

-- Invoices: org member OR admin
DROP POLICY IF EXISTS invoices_select ON invoices;
CREATE POLICY invoices_select ON invoices FOR SELECT
    USING (app_auth.is_org_member(organization_id) OR app_auth.is_admin());

-- Subscriptions: org member OR admin
DROP POLICY IF EXISTS subscriptions_select ON subscriptions;
CREATE POLICY subscriptions_select ON subscriptions FOR SELECT
    USING (app_auth.is_org_member(organization_id) OR app_auth.is_admin());

-- Budget usage: admin only
DROP POLICY IF EXISTS budget_usage_select ON budget_usage;
CREATE POLICY budget_usage_select ON budget_usage FOR SELECT
    USING (app_auth.is_admin());

-- Memory episodes: user owns episode OR admin
DROP POLICY IF EXISTS memory_episodes_select ON memory_episodes;
CREATE POLICY memory_episodes_select ON memory_episodes FOR SELECT
    USING (user_id = app_auth.current_user_id() OR app_auth.is_admin());

-- Memory patterns: org member of project OR admin
DROP POLICY IF EXISTS memory_patterns_select ON memory_patterns;
CREATE POLICY memory_patterns_select ON memory_patterns FOR SELECT
    USING (EXISTS (
        SELECT 1 FROM projects p
        WHERE p.id = memory_patterns.project_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());

-- Webhook endpoints: user owns endpoint OR admin
DROP POLICY IF EXISTS webhook_endpoints_policy ON webhook_endpoints;
CREATE POLICY webhook_endpoints_policy ON webhook_endpoints FOR ALL
    USING (user_id = app_auth.current_user_id() OR app_auth.is_admin());

-- Webhook deliveries: endpoint owner OR admin
DROP POLICY IF EXISTS webhook_deliveries_policy ON webhook_deliveries;
CREATE POLICY webhook_deliveries_policy ON webhook_deliveries FOR ALL
    USING (EXISTS (
        SELECT 1 FROM webhook_endpoints e
        WHERE e.id = webhook_deliveries.endpoint_id
        AND (e.user_id = app_auth.current_user_id() OR app_auth.is_admin())
    ));

-- Audit logs: user owns log OR admin
DROP POLICY IF EXISTS audit_logs_select ON audit_logs;
CREATE POLICY audit_logs_select ON audit_logs FOR SELECT
    USING (user_id = app_auth.current_user_id() OR app_auth.is_admin());

DROP POLICY IF EXISTS audit_logs_insert ON audit_logs;
CREATE POLICY audit_logs_insert ON audit_logs FOR INSERT
    WITH CHECK (app_auth.current_user_id() IS NOT NULL OR app_auth.is_admin());

-- Skill embeddings: public read
DROP POLICY IF EXISTS skill_embeddings_select ON skill_embeddings;
CREATE POLICY skill_embeddings_select ON skill_embeddings FOR SELECT
    USING (true);

-- Feature flags: enabled flags visible to all, admin sees all
DROP POLICY IF EXISTS feature_flags_policy ON feature_flags;
CREATE POLICY feature_flags_policy ON feature_flags FOR ALL
    USING (enabled = true OR app_auth.is_admin());

-- Knowledge graph nodes: org member of project OR admin
DROP POLICY IF EXISTS kg_nodes_select ON kg_nodes;
CREATE POLICY kg_nodes_select ON kg_nodes FOR SELECT
    USING (EXISTS (
        SELECT 1 FROM projects p
        WHERE p.id::text = kg_nodes.project_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());

-- Knowledge graph edges: org member of project OR admin
DROP POLICY IF EXISTS kg_edges_select ON kg_edges;
CREATE POLICY kg_edges_select ON kg_edges FOR SELECT
    USING (EXISTS (
        SELECT 1 FROM projects p
        WHERE p.id::text = kg_edges.project_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());

-- Knowledge graph control rules: org member of project OR admin
DROP POLICY IF EXISTS kg_control_rules_select ON kg_control_rules;
CREATE POLICY kg_control_rules_select ON kg_control_rules FOR SELECT
    USING (EXISTS (
        SELECT 1 FROM projects p
        WHERE p.id::text = kg_control_rules.project_id AND app_auth.is_org_member(p.org_id)
    ) OR app_auth.is_admin());