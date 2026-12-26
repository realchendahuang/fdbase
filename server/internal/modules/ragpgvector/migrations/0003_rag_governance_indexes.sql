-- fdbase:no-tx
-- 0003_rag_governance_indexes.sql: Non-blocking concurrent GIN/B-Tree indexes for RAG governance & ACL pushdown.
-- Owned exclusively by internal/modules/ragpgvector.

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_document_chunks_allowed_principals_gin
    ON document_chunks USING gin (allowed_principals);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_document_chunks_tags_gin
    ON document_chunks USING gin (tags);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_document_chunks_space_lifecycle
    ON document_chunks (space_id, lifecycle_status);
