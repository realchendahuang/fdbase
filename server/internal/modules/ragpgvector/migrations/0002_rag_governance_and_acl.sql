-- 0002_rag_governance_and_acl.sql: RAG Governance, Authority Weighting, ACL Pushdown, and Prompt-Injection Risk.
-- Owned exclusively by internal/modules/ragpgvector.
-- Strictly Expand-and-Contract compliant and idempotent (ADD COLUMN IF NOT EXISTS / CREATE INDEX IF NOT EXISTS).
-- fdbase:risk=safe

ALTER TABLE document_chunks
    ADD COLUMN IF NOT EXISTS lifecycle_status   TEXT NOT NULL DEFAULT 'published';

ALTER TABLE document_chunks
    ADD COLUMN IF NOT EXISTS authority_score    DOUBLE PRECISION NOT NULL DEFAULT 1.0;

ALTER TABLE document_chunks
    ADD COLUMN IF NOT EXISTS acl_scope_id       UUID;

ALTER TABLE document_chunks
    ADD COLUMN IF NOT EXISTS allowed_principals TEXT[] NOT NULL DEFAULT '{}'::text[];

ALTER TABLE document_chunks
    ADD COLUMN IF NOT EXISTS tags               TEXT[] NOT NULL DEFAULT '{}'::text[];

ALTER TABLE document_chunks
    ADD COLUMN IF NOT EXISTS published_at       TIMESTAMPTZ;

ALTER TABLE document_chunks
    ADD COLUMN IF NOT EXISTS injection_risk     TEXT NOT NULL DEFAULT 'none';

-- Backfill empty allowed_principals to space-level principal for existing rows (idempotent).
UPDATE document_chunks
SET allowed_principals = ARRAY['space:' || space_id::text]
WHERE allowed_principals IS NULL OR cardinality(allowed_principals) = 0;
