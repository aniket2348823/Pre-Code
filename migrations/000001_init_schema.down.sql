-- VigilAgent Database Schema Down Migration (reverse of 000001 up).
--
-- Order matters: views depend on tables, triggers depend on functions/tables,
-- and the auth functions depend on the core tables. Drop in reverse dependency
-- order so no object blocks a DROP TABLE.

-- 1. Monitoring views (CASCADE removes any dependent objects).
DROP VIEW IF EXISTS v_top_agents CASCADE;
DROP VIEW IF EXISTS v_task_stats CASCADE;
DROP VIEW IF EXISTS v_org_cost_24h CASCADE;
DROP VIEW IF EXISTS v_index_usage CASCADE;
DROP VIEW IF EXISTS v_table_sizes CASCADE;
DROP VIEW IF EXISTS v_active_connections CASCADE;

-- 2. Updated_at triggers. The up migration creates them dynamically as
--    set_updated_at_<table> (see SECTION 2), not as update_<table>_updated_at.
DO $$
DECLARE
    t TEXT;
BEGIN
    FOR t IN
        SELECT table_name
        FROM information_schema.columns
        WHERE table_schema = 'public' AND column_name = 'updated_at'
    LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS set_updated_at_%I ON public.%I;', t, t);
    END LOOP;
END $$;

-- 3. Tables, children before parents.
DROP TABLE IF EXISTS feature_flags;
DROP TABLE IF EXISTS skill_embeddings;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS webhook_deliveries;
DROP TABLE IF EXISTS webhook_endpoints;
DROP TABLE IF EXISTS budget_usage;
DROP TABLE IF EXISTS memory_patterns;
DROP TABLE IF EXISTS memory_episodes;
DROP TABLE IF EXISTS api_keys;
DROP TABLE IF EXISTS skill_installs;
DROP TABLE IF EXISTS skill_ratings;
DROP TABLE IF EXISTS skills;
DROP TABLE IF EXISTS subscriptions;
DROP TABLE IF EXISTS invoices;
DROP TABLE IF EXISTS alerts;
DROP TABLE IF EXISTS tasks;
DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS agents;
DROP TABLE IF EXISTS projects;
DROP TABLE IF EXISTS organization_members;
DROP TABLE IF EXISTS organizations;
DROP TABLE IF EXISTS users;

-- 4. Functions (both schemas). Public helper functions created in SECTION 3
--    and SECTION 5 previously blocked a clean rollback.
DROP FUNCTION IF EXISTS public.update_updated_at_column();
DROP FUNCTION IF EXISTS public.check_db_health();
DROP FUNCTION IF EXISTS app_auth.is_admin();
DROP FUNCTION IF EXISTS app_auth.is_org_owner();
DROP FUNCTION IF EXISTS app_auth.is_org_member();
DROP FUNCTION IF EXISTS app_auth.current_user_id();
DROP FUNCTION IF EXISTS app_auth.set_current_user_id(UUID);

-- 5. Auth schema and extensions installed by the up migration.
--    pg_trgm was also installed by 000001 and must be removed as well.
DROP SCHEMA IF EXISTS app_auth CASCADE;
DROP EXTENSION IF EXISTS vector;
DROP EXTENSION IF EXISTS "uuid-ossp";
DROP EXTENSION IF EXISTS pg_trgm;
