-- Migration 000004 DOWN: Drop indexes, RLS policies added in up migration

-- Drop HNSW vector indexes
DROP INDEX CONCURRENTLY IF EXISTS idx_kg_nodes_embedding_hnsw;
DROP INDEX CONCURRENTLY IF EXISTS idx_memory_patterns_embedding_hnsw;
DROP INDEX CONCURRENTLY IF EXISTS idx_memory_episodes_embedding_hnsw;
DROP INDEX CONCURRENTLY IF EXISTS idx_skill_embeddings_embedding_hnsw;
DROP INDEX CONCURRENTLY IF EXISTS idx_skills_embedding_hnsw;
DROP INDEX CONCURRENTLY IF EXISTS idx_events_embedding_hnsw;

-- Drop partial indexes for soft-delete
DROP INDEX CONCURRENTLY IF EXISTS idx_tasks_active_by_user_partial;
DROP INDEX CONCURRENTLY IF EXISTS idx_tasks_active_partial;
DROP INDEX CONCURRENTLY IF EXISTS idx_sessions_active_partial;
DROP INDEX CONCURRENTLY IF EXISTS idx_agents_active_partial;
DROP INDEX CONCURRENTLY IF EXISTS idx_projects_active_partial;
DROP INDEX CONCURRENTLY IF EXISTS idx_users_active_partial;

-- Drop foreign key indexes
DROP INDEX CONCURRENTLY IF EXISTS idx_kg_control_rules_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_kg_edges_to_node;
DROP INDEX CONCURRENTLY IF EXISTS idx_kg_edges_from_node;
DROP INDEX CONCURRENTLY IF EXISTS idx_kg_nodes_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_skill_embeddings_skill_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_memory_patterns_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_memory_patterns_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_memory_episodes_session_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_memory_episodes_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_memory_episodes_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_audit_logs_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_webhook_deliveries_endpoint_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_webhook_endpoints_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_subscriptions_org_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_invoices_org_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_alerts_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_alerts_org_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_skill_installs_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_skill_installs_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_skill_installs_skill_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_skill_ratings_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_skill_ratings_skill_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_api_keys_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_tasks_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_tasks_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_events_session_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_sessions_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_sessions_agent_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_sessions_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_agents_project_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_projects_org_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_org_members_user_id;
DROP INDEX CONCURRENTLY IF EXISTS idx_org_members_org_id;

-- Drop RLS policies
DROP POLICY IF EXISTS kg_control_rules_select ON kg_control_rules;
DROP POLICY IF EXISTS kg_edges_select ON kg_edges;
DROP POLICY IF EXISTS kg_nodes_select ON kg_nodes;
DROP POLICY IF EXISTS feature_flags_policy ON feature_flags;
DROP POLICY IF EXISTS skill_embeddings_select ON skill_embeddings;
DROP POLICY IF EXISTS audit_logs_insert ON audit_logs;
DROP POLICY IF EXISTS audit_logs_select ON audit_logs;
DROP POLICY IF EXISTS webhook_deliveries_policy ON webhook_deliveries;
DROP POLICY IF EXISTS webhook_endpoints_policy ON webhook_endpoints;
DROP POLICY IF EXISTS memory_patterns_select ON memory_patterns;
DROP POLICY IF EXISTS memory_episodes_select ON memory_episodes;
DROP POLICY IF EXISTS budget_usage_select ON budget_usage;
DROP POLICY IF EXISTS subscriptions_select ON subscriptions;
DROP POLICY IF EXISTS invoices_select ON invoices;
DROP POLICY IF EXISTS alerts_select ON alerts;
DROP POLICY IF EXISTS skill_installs_select ON skill_installs;
DROP POLICY IF EXISTS skill_ratings_select ON skill_ratings;
DROP POLICY IF EXISTS skills_select ON skills;
DROP POLICY IF EXISTS api_keys_select ON api_keys;
DROP POLICY IF EXISTS tasks_select ON tasks;
DROP POLICY IF EXISTS events_select ON events;
DROP POLICY IF EXISTS sessions_select ON sessions;
DROP POLICY IF EXISTS agents_select ON agents;
DROP POLICY IF EXISTS org_members_select ON organization_members;

-- Disable RLS on tables (optional - but good for clean rollback)
ALTER TABLE IF EXISTS kg_control_rules DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS kg_edges DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS kg_nodes DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS feature_flags DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skill_embeddings DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS audit_logs DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS webhook_deliveries DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS webhook_endpoints DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS memory_patterns DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS memory_episodes DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS budget_usage DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS subscriptions DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS invoices DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS alerts DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skill_installs DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skill_ratings DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS skills DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS api_keys DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS tasks DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS events DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS sessions DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS agents DISABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS organization_members DISABLE ROW LEVEL SECURITY;