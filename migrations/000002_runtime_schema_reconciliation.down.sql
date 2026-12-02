-- Reverse 000002. Runtime-contract columns are dropped; baseline NOT NULL
-- constraints are restored after repairing rows written through the runtime
-- contract (which never populated slug/skill_type).

ALTER TABLE memory_patterns DROP COLUMN IF EXISTS file_patterns;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS embedding;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS observation_count;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS confidence;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS examples;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS description;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS name;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS pattern_type;
ALTER TABLE memory_patterns DROP COLUMN IF EXISTS user_id;

ALTER TABLE memory_episodes DROP COLUMN IF EXISTS updated_at;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS expires_at;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS tags;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS access_count;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS importance;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS task_id;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS summary;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS title;
ALTER TABLE memory_episodes DROP COLUMN IF EXISTS episode_type;

ALTER TABLE skill_embeddings DROP COLUMN IF EXISTS updated_at;
ALTER TABLE skill_embeddings DROP COLUMN IF EXISTS content_text;

ALTER TABLE skill_installs DROP COLUMN IF EXISTS config;
ALTER TABLE skill_installs DROP COLUMN IF EXISTS status;

ALTER TABLE skills DROP COLUMN IF EXISTS is_verified;
ALTER TABLE skills DROP COLUMN IF EXISTS rating_count;
ALTER TABLE skills DROP COLUMN IF EXISTS rating;
ALTER TABLE skills DROP COLUMN IF EXISTS downloads;
ALTER TABLE skills DROP COLUMN IF EXISTS manifest;
ALTER TABLE skills DROP COLUMN IF EXISTS permissions;
ALTER TABLE skills DROP COLUMN IF EXISTS author;

UPDATE skills SET slug = id::text WHERE slug IS NULL;
UPDATE skills SET skill_type = 'general' WHERE skill_type IS NULL;
ALTER TABLE skills ALTER COLUMN slug SET NOT NULL;
ALTER TABLE skills ALTER COLUMN skill_type SET NOT NULL;
