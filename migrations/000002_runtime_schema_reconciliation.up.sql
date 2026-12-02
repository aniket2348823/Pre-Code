-- Reconcile the 000001 baseline with the runtime schema contract consumed by
-- internal/repository/skill.go and internal/skills/rag.go.
--
-- Source of truth: the Go application model (repository.Skill /
-- api.contract.Skill) and its handlers. Migration 000001 defined a different
-- skills shape (slug NOT NULL, skill_type NOT NULL, author_id, config,
-- download_count, avg_rating) that no repository query can satisfy: INSERTs
-- omit slug/skill_type and every SELECT references columns that do not exist.
-- Baseline columns are RETAINED (additive, forward-only fix); only the two
-- impossible NOT NULL constraints are relaxed.

-- The Go model has no slug/skill_type fields; leave them nullable so the
-- repository INSERT succeeds. UNIQUE on slug still permits NULLs in Postgres.
ALTER TABLE skills ALTER COLUMN slug DROP NOT NULL;
ALTER TABLE skills ALTER COLUMN skill_type DROP NOT NULL;

-- Columns referenced by every skills query in internal/repository/skill.go
-- and internal/skills/rag.go. All additive with safe defaults.
ALTER TABLE skills ADD COLUMN IF NOT EXISTS author VARCHAR(255);
ALTER TABLE skills ADD COLUMN IF NOT EXISTS permissions JSONB DEFAULT '[]'::jsonb;
ALTER TABLE skills ADD COLUMN IF NOT EXISTS manifest BYTEA;
ALTER TABLE skills ADD COLUMN IF NOT EXISTS downloads INTEGER NOT NULL DEFAULT 0;
ALTER TABLE skills ADD COLUMN IF NOT EXISTS rating DECIMAL(3, 2) NOT NULL DEFAULT 0;
ALTER TABLE skills ADD COLUMN IF NOT EXISTS rating_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE skills ADD COLUMN IF NOT EXISTS is_verified BOOLEAN NOT NULL DEFAULT false;

-- skill_installs.status / config are written by SkillRepository.Install.
ALTER TABLE skill_installs ADD COLUMN IF NOT EXISTS status VARCHAR(50) DEFAULT 'installed';
ALTER TABLE skill_installs ADD COLUMN IF NOT EXISTS config JSONB DEFAULT '{}'::jsonb;

-- RAGEngine.IndexSkill writes content_text and updates updated_at.
-- 000001 created skill_embeddings without either column.
ALTER TABLE skill_embeddings ADD COLUMN IF NOT EXISTS content_text TEXT;
ALTER TABLE skill_embeddings ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ DEFAULT NOW();

-- memory.EpisodicStore / SemanticStore write these columns. 000001 created
-- only a minimal memory_episodes / memory_patterns shape; add the rest
-- additively rather than changing any existing column meaning.
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS episode_type VARCHAR(100);
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS title VARCHAR(255);
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS summary TEXT;
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS task_id UUID;
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS importance DOUBLE PRECISION DEFAULT 0;
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS access_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS tags JSONB DEFAULT '[]'::jsonb;
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
ALTER TABLE memory_episodes ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ DEFAULT NOW();

ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS pattern_type VARCHAR(100);
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS name VARCHAR(255);
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS description TEXT;
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS examples JSONB DEFAULT '[]'::jsonb;
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS confidence DOUBLE PRECISION DEFAULT 0.5;
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS observation_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS embedding extensions.vector(1536);
ALTER TABLE memory_patterns ADD COLUMN IF NOT EXISTS file_patterns JSONB DEFAULT '[]'::jsonb;
