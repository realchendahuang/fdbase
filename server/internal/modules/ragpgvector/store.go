package ragpgvector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/platform/db"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	// TableName is the PostgreSQL polymorphic chunk/vector table owned exclusively by ext-rag-pgvector.
	TableName = "document_chunks"

	// hnswAdvisoryLockKey serializes CONCURRENTLY HNSW index DDL on document_chunks across
	// processes ("FDB_HNSW" in ASCII). PostgreSQL forbids concurrent CREATE/DROP INDEX CONCURRENTLY
	// on the same table (SQLSTATE 40P01).
	hnswAdvisoryLockKey int64 = 0x4644425F484E5357

	defaultSearchTopK             = 10
	maxSearchTopK                 = 50
	defaultCandidateLimit         = 40
	defaultRRFK                   = 60
	defaultHNSWEfSearch           = 64
	defaultLowConfidenceThreshold = 0.005

	// AuthorityScoreCanonical is the ranking multiplier for canonical/authoritative KB documents.
	AuthorityScoreCanonical = 1.3
	// AuthorityScoreStandard is the baseline ranking multiplier for standard published documents.
	AuthorityScoreStandard = 1.0
	// AuthorityScoreDraft is the ranking multiplier for draft/in_review documents.
	AuthorityScoreDraft = 0.5
	// AuthorityScoreDeprecated is the ranking multiplier for deprecated/archived documents.
	AuthorityScoreDeprecated = 0.1
)

var (
	// ErrInvalidInput indicates malformed query or indexing parameters.
	ErrInvalidInput = errors.New("ragpgvector: invalid input")

	// hnswDDLSem serializes in-process HNSW index DDL across all Store instances.
	hnswDDLSem = make(chan struct{}, 1)
)

// Compile-time assertion that Store implements the contracts.ChunkIndexStore SPI.
var _ contracts.ChunkIndexStore = (*Store)(nil)

// Store is the sole owner of all PostgreSQL `document_chunks` read/write/index/HNSW SQL.
// When pgvector is absent on a standard PG17 host, vector/HNSW paths automatically degrade
// cleanly to dual-track PostgreSQL FTS (`simple` || `english`).
type Store struct {
	pool           *pgxpool.Pool
	directPool     *pgxpool.Pool
	admission      *memory.Admission
	pgVectorState  atomic.Int32 // 0=unknown, 1=installed, 2=absent
	ensuredIndexes sync.Map     // indexName -> struct{}

	busMu                  sync.RWMutex
	bus                    drivers.EventBus
	lowConfidenceThreshold float64
}

// NewStore constructs a PG17/pgvector-backed ChunkIndexStore using pool for both
// transactional queries and DDL fallback when no separate Direct DSN pool is configured.
func NewStore(pool *pgxpool.Pool, admission *memory.Admission) *Store {
	return NewStoreWithPools(pool, nil, admission)
}

// NewStoreWithPools constructs a PG17/pgvector-backed ChunkIndexStore with explicit
// Pooled (OLTP/search) and Direct (session advisory lock, SET, CREATE INDEX CONCURRENTLY) pools.
func NewStoreWithPools(pool, directPool *pgxpool.Pool, admission *memory.Admission) *Store {
	if directPool == nil {
		directPool = pool
	}
	return &Store{
		pool:                   pool,
		directPool:             directPool,
		admission:              admission,
		lowConfidenceThreshold: defaultLowConfidenceThreshold,
	}
}

// SetEventBus attaches an EventBus used to emit kb.gap.detected on 0-hit or low-confidence searches.
func (s *Store) SetEventBus(bus drivers.EventBus) {
	if s == nil {
		return
	}
	s.busMu.Lock()
	s.bus = bus
	s.busMu.Unlock()
}

// SetLowConfidenceThreshold overrides the score threshold below which kb.gap.detected is emitted.
func (s *Store) SetLowConfidenceThreshold(threshold float64) {
	if s == nil || threshold <= 0 {
		return
	}
	s.busMu.Lock()
	s.lowConfidenceThreshold = threshold
	s.busMu.Unlock()
}

func (s *Store) resolveEventBus() (drivers.EventBus, float64) {
	if s == nil {
		return nil, defaultLowConfidenceThreshold
	}
	s.busMu.RLock()
	bus := s.bus
	thr := s.lowConfidenceThreshold
	s.busMu.RUnlock()
	if thr <= 0 {
		thr = defaultLowConfidenceThreshold
	}
	return bus, thr
}

// DirectPool returns the dedicated Direct DSN pool used for non-transactional DDL,
// falling back to Pool when DirectPool was not explicitly configured.
func (s *Store) DirectPool() *pgxpool.Pool {
	return s.ddlPool()
}

func (s *Store) ddlPool() *pgxpool.Pool {
	if s == nil {
		return nil
	}
	if s.directPool != nil {
		return s.directPool
	}
	return s.pool
}

// SetPGVectorAvailable overrides cached pgvector capability detection (useful for startup wiring or tests).
func (s *Store) SetPGVectorAvailable(available bool) {
	if s == nil {
		return
	}
	if available {
		s.pgVectorState.Store(1)
	} else {
		s.pgVectorState.Store(2)
	}
}

// HasPGVector reports whether the target PostgreSQL instance has the pgvector extension installed.
func (s *Store) HasPGVector(ctx context.Context) bool {
	probePool := s.ddlPool()
	if s == nil || probePool == nil {
		return s != nil && s.pgVectorState.Load() == 1
	}
	switch s.pgVectorState.Load() {
	case 1:
		return true
	case 2:
		return false
	}
	var installed bool
	if err := probePool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname = 'vector')`).Scan(&installed); err != nil {
		return false
	}
	if installed {
		s.pgVectorState.Store(1)
		return true
	}
	s.pgVectorState.Store(2)
	return false
}

type resolvedChunkGov struct {
	lifecycleStatus   string
	authorityScore    float64
	aclScopeID        *string
	allowedPrincipals []string
	tags              []string
	publishedAt       *time.Time
	injectionRisk     string
}

// AuthorityScoreForTier maps an authority tier and lifecycle status to its canonical ranking weight:
// canonical=1.3, standard=1.0, draft=0.5, deprecated=0.1.
func AuthorityScoreForTier(authorityTier, lifecycleStatus string) float64 {
	switch strings.ToLower(strings.TrimSpace(lifecycleStatus)) {
	case "deprecated", "archived":
		return AuthorityScoreDeprecated
	case "draft", "in_review":
		return AuthorityScoreDraft
	}
	switch strings.ToLower(strings.TrimSpace(authorityTier)) {
	case "canonical":
		return AuthorityScoreCanonical
	case "draft":
		return AuthorityScoreDraft
	case "deprecated", "archived":
		return AuthorityScoreDeprecated
	default:
		return AuthorityScoreStandard
	}
}

func resolveChunkGovernanceFields(spaceID string, ch contracts.ChunkRecord) resolvedChunkGov {
	status := strings.ToLower(strings.TrimSpace(ch.LifecycleStatus))
	if status == "" {
		if ch.AnchorMeta != nil {
			if raw, ok := ch.AnchorMeta["lifecycle_status"].(string); ok && strings.TrimSpace(raw) != "" {
				status = strings.ToLower(strings.TrimSpace(raw))
			}
		}
	}
	switch status {
	case "draft", "in_review", "published", "deprecated", "archived":
	default:
		status = "published"
	}

	authority := ch.AuthorityScore
	if authority <= 0 {
		tier := ""
		if ch.AnchorMeta != nil {
			if raw, ok := ch.AnchorMeta["authority_tier"].(string); ok {
				tier = raw
			}
		}
		authority = AuthorityScoreForTier(tier, status)
	}

	var scopePtr *string
	if rawScope := strings.TrimSpace(ch.ACLScopeID); rawScope != "" {
		if parsed, err := uuid.Parse(rawScope); err == nil {
			s := parsed.String()
			scopePtr = &s
		}
	}

	var principals []string
	if ch.AllowedPrincipals != nil {
		principals = normalizeStringList(ch.AllowedPrincipals)
		if principals == nil {
			principals = []string{}
		}
	} else if metaPrincipals, found := extractAnchorStringSlice(ch.AnchorMeta, "allowed_principals"); found {
		principals = metaPrincipals
	} else {
		principals = []string{"space:" + spaceID}
	}

	tags := normalizeStringList(ch.Tags)
	if tags == nil {
		tags = []string{}
	}

	var pubAt *time.Time
	if ch.PublishedAt != nil && !ch.PublishedAt.IsZero() {
		t := ch.PublishedAt.UTC()
		pubAt = &t
	}

	risk := strings.TrimSpace(ch.InjectionRisk)
	if risk != "" {
		risk = string(extsdk.NormalizeInjectionRisk(risk))
	} else {
		risk = string(extsdk.ClassifyPromptInjection(ch.Content))
	}

	return resolvedChunkGov{
		lifecycleStatus:   status,
		authorityScore:    authority,
		aclScopeID:        scopePtr,
		allowedPrincipals: principals,
		tags:              tags,
		publishedAt:       pubAt,
		injectionRisk:     risk,
	}
}

func extractAnchorStringSlice(meta map[string]any, key string) ([]string, bool) {
	if meta == nil {
		return nil, false
	}
	raw, exists := meta[key]
	if !exists || raw == nil {
		return nil, false
	}
	switch v := raw.(type) {
	case []string:
		norm := normalizeStringList(v)
		if norm == nil {
			return []string{}, true
		}
		return norm, true
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		norm := normalizeStringList(out)
		if norm == nil {
			return []string{}, true
		}
		return norm, true
	default:
		return nil, false
	}
}

func marshalStringSliceJSON(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	b, err := json.Marshal(items)
	if err != nil || len(b) == 0 {
		return "[]"
	}
	return string(b)
}

// ReplaceSourceChunks atomically replaces all chunks for (space_id, source_provider, source_uri)
// using a single batched UNNEST upsert transaction. Pure FTS writes omit the ::vector cast so
// standard PG17 without pgvector works cleanly.
func (s *Store) ReplaceSourceChunks(ctx context.Context, spaceID, provider, sourceURI string, chunks []contracts.ChunkRecord) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if s == nil || s.pool == nil {
		return 0, nil
	}
	spaceID = strings.TrimSpace(spaceID)
	provider = strings.TrimSpace(provider)
	sourceURI = strings.TrimSpace(sourceURI)
	if spaceID == "" || provider == "" || sourceURI == "" {
		return 0, fmt.Errorf("%w: space_id, source_provider, and source_uri are required", ErrInvalidInput)
	}

	type preparedChunk struct {
		chunkIndex        int
		parentChunkIndex  int
		blockType         string
		headingPath       string
		content           string
		anchorJSON        string
		sourceKind        string
		sourceRev         string
		embLit            string
		embDim            int
		embModel          string
		hasEmb            bool
		simpleTerms       string
		englishTerms      string
		lifecycleStatus   string
		authorityScore    float64
		aclScopeID        *string
		allowedPrincipals string // JSON array string for safe PG unnest
		tagsJSON          string // JSON array string for safe PG unnest
		publishedAt       *time.Time
		injectionRisk     string
	}

	prepared := make([]preparedChunk, 0, len(chunks))
	idxByChunkIndex := make(map[int]int, len(chunks))
	hasAnyEmbedding := false

	for i, ch := range chunks {
		anchorJSON, err := marshalAnchorMap(ch.AnchorMeta)
		if err != nil {
			return 0, fmt.Errorf("ragpgvector: marshal anchor_meta: %w", err)
		}

		simpleTerms := ch.SimpleTerms
		englishTerms := ch.EnglishTerms
		if simpleTerms == "" && englishTerms == "" {
			tokenSource := strings.TrimSpace(strings.Join([]string{ch.HeadingPath, ch.Content}, " "))
			parts := db.SplitSearchQuery(tokenSource)
			simpleTerms = parts.SimpleTerms
			englishTerms = parts.EnglishTerms
		}

		var embLit string
		var embDim int
		var embModel string
		var hasEmb bool
		if len(ch.Embedding) > 0 {
			dim := ch.EmbeddingDim
			if dim <= 0 {
				dim = len(ch.Embedding)
			}
			if err := db.ValidateEmbeddingModel(ch.EmbeddingModel); err != nil {
				return 0, err
			}
			if err := db.ValidateEmbeddingDim(dim); err != nil {
				return 0, err
			}
			vecLit, err := formatVectorLiteral(ch.Embedding)
			if err != nil {
				return 0, fmt.Errorf("ragpgvector: format chunk %d embedding: %w", i, err)
			}
			embLit = vecLit
			embDim = dim
			embModel = ch.EmbeddingModel
			hasEmb = true
			hasAnyEmbedding = true
		}

		parentIdx := ch.ParentChunkIndex
		if parentIdx == 0 && ch.ChunkIndex == 0 {
			parentIdx = -1
		}
		blockType := strings.TrimSpace(ch.BlockType)
		if blockType == "" {
			blockType = "paragraph"
		}
		kind := strings.TrimSpace(ch.SourceKind)
		if kind == "" {
			kind = "file"
		}

		gov := resolveChunkGovernanceFields(spaceID, ch)
		pc := preparedChunk{
			chunkIndex:        ch.ChunkIndex,
			parentChunkIndex:  parentIdx,
			blockType:         blockType,
			headingPath:       ch.HeadingPath,
			content:           ch.Content,
			anchorJSON:        anchorJSON,
			sourceKind:        kind,
			sourceRev:         ch.SourceRev,
			embLit:            embLit,
			embDim:            embDim,
			embModel:          embModel,
			hasEmb:            hasEmb,
			simpleTerms:       simpleTerms,
			englishTerms:      englishTerms,
			lifecycleStatus:   gov.lifecycleStatus,
			authorityScore:    gov.authorityScore,
			aclScopeID:        gov.aclScopeID,
			allowedPrincipals: marshalStringSliceJSON(gov.allowedPrincipals),
			tagsJSON:          marshalStringSliceJSON(gov.tags),
			publishedAt:       gov.publishedAt,
			injectionRisk:     gov.injectionRisk,
		}
		if prevIdx, exists := idxByChunkIndex[ch.ChunkIndex]; exists {
			prepared[prevIdx] = pc
		} else {
			idxByChunkIndex[ch.ChunkIndex] = len(prepared)
			prepared = append(prepared, pc)
		}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("ragpgvector: begin replace tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var batch pgx.Batch
	batch.Queue(`
		DELETE FROM document_chunks
		WHERE space_id = $1::uuid AND source_provider = $2 AND source_uri = $3
	`, spaceID, provider, sourceURI)

	if len(prepared) > 0 {
		n := len(prepared)
		sourceKinds := make([]string, n)
		sourceRevs := make([]string, n)
		chunkIndexes := make([]int32, n)
		parentIndexes := make([]int32, n)
		blockTypes := make([]string, n)
		headingPaths := make([]string, n)
		contents := make([]string, n)
		anchorMetas := make([]string, n)
		simpleTerms := make([]string, n)
		englishTerms := make([]string, n)
		lifecycleStatuses := make([]string, n)
		authorityScores := make([]float64, n)
		aclScopeIDs := make([]*string, n)
		allowedPrincipalsJSON := make([]string, n)
		tagsJSONs := make([]string, n)
		publishedAts := make([]*time.Time, n)
		injectionRisks := make([]string, n)

		for i, pc := range prepared {
			sourceKinds[i] = pc.sourceKind
			sourceRevs[i] = pc.sourceRev
			chunkIndexes[i] = int32(pc.chunkIndex)
			parentIndexes[i] = int32(pc.parentChunkIndex)
			blockTypes[i] = pc.blockType
			headingPaths[i] = pc.headingPath
			contents[i] = pc.content
			anchorMetas[i] = pc.anchorJSON
			simpleTerms[i] = pc.simpleTerms
			englishTerms[i] = pc.englishTerms
			lifecycleStatuses[i] = pc.lifecycleStatus
			authorityScores[i] = pc.authorityScore
			aclScopeIDs[i] = pc.aclScopeID
			allowedPrincipalsJSON[i] = pc.allowedPrincipals
			tagsJSONs[i] = pc.tagsJSON
			publishedAts[i] = pc.publishedAt
			injectionRisks[i] = pc.injectionRisk
		}

		if hasAnyEmbedding {
			embLits := make([]string, n)
			embDims := make([]*int32, n)
			embModels := make([]string, n)
			for i, pc := range prepared {
				if pc.hasEmb {
					embLits[i] = pc.embLit
					d := int32(pc.embDim)
					embDims[i] = &d
					embModels[i] = pc.embModel
				}
			}
			batch.Queue(`
				INSERT INTO document_chunks (
					space_id, source_provider, source_kind, source_uri, source_rev,
					chunk_index, parent_chunk_index, block_type, heading_path, content, anchor_meta,
					embedding, embedding_dim, embedding_model, search_tokens,
					lifecycle_status, authority_score, acl_scope_id, allowed_principals, tags, published_at, injection_risk
				)
				SELECT
					$1::uuid, $2, u.source_kind, $3, u.source_rev,
					u.chunk_index, u.parent_chunk_index, u.block_type, u.heading_path, u.content, u.anchor_meta::jsonb,
					NULLIF(u.emb_lit, '')::vector, u.emb_dim, u.emb_model,
					to_tsvector('simple', u.simple_terms) || to_tsvector('english', u.english_terms),
					u.lifecycle_status, u.authority_score, u.acl_scope_id,
					ARRAY(SELECT jsonb_array_elements_text(u.allowed_principals_json::jsonb)),
					ARRAY(SELECT jsonb_array_elements_text(u.tags_json::jsonb)),
					u.published_at, u.injection_risk
				FROM unnest(
					$4::text[], $5::text[],
					$6::int[], $7::int[], $8::text[], $9::text[], $10::text[], $11::text[],
					$12::text[], $13::int[], $14::text[], $15::text[], $16::text[],
					$17::text[], $18::float8[], $19::uuid[], $20::text[], $21::text[], $22::timestamptz[], $23::text[]
				) AS u(
					source_kind, source_rev,
					chunk_index, parent_chunk_index, block_type, heading_path, content, anchor_meta,
					emb_lit, emb_dim, emb_model, simple_terms, english_terms,
					lifecycle_status, authority_score, acl_scope_id, allowed_principals_json, tags_json, published_at, injection_risk
				)
				ON CONFLICT (space_id, source_provider, source_uri, chunk_index)
				DO UPDATE SET
					source_kind = EXCLUDED.source_kind,
					source_rev = EXCLUDED.source_rev,
					parent_chunk_index = EXCLUDED.parent_chunk_index,
					block_type = EXCLUDED.block_type,
					heading_path = EXCLUDED.heading_path,
					content = EXCLUDED.content,
					anchor_meta = EXCLUDED.anchor_meta,
					embedding = EXCLUDED.embedding,
					embedding_dim = EXCLUDED.embedding_dim,
					embedding_model = EXCLUDED.embedding_model,
					search_tokens = EXCLUDED.search_tokens,
					lifecycle_status = EXCLUDED.lifecycle_status,
					authority_score = EXCLUDED.authority_score,
					acl_scope_id = EXCLUDED.acl_scope_id,
					allowed_principals = EXCLUDED.allowed_principals,
					tags = EXCLUDED.tags,
					published_at = EXCLUDED.published_at,
					injection_risk = EXCLUDED.injection_risk,
					created_at = now()
			`,
				spaceID, provider, sourceURI,
				sourceKinds, sourceRevs,
				chunkIndexes, parentIndexes, blockTypes, headingPaths, contents, anchorMetas,
				embLits, embDims, embModels, simpleTerms, englishTerms,
				lifecycleStatuses, authorityScores, aclScopeIDs, allowedPrincipalsJSON, tagsJSONs, publishedAts, injectionRisks,
			)
		} else {
			batch.Queue(`
				INSERT INTO document_chunks (
					space_id, source_provider, source_kind, source_uri, source_rev,
					chunk_index, parent_chunk_index, block_type, heading_path, content, anchor_meta,
					embedding_dim, embedding_model, search_tokens,
					lifecycle_status, authority_score, acl_scope_id, allowed_principals, tags, published_at, injection_risk
				)
				SELECT
					$1::uuid, $2, u.source_kind, $3, u.source_rev,
					u.chunk_index, u.parent_chunk_index, u.block_type, u.heading_path, u.content, u.anchor_meta::jsonb,
					NULL::int, '',
					to_tsvector('simple', u.simple_terms) || to_tsvector('english', u.english_terms),
					u.lifecycle_status, u.authority_score, u.acl_scope_id,
					ARRAY(SELECT jsonb_array_elements_text(u.allowed_principals_json::jsonb)),
					ARRAY(SELECT jsonb_array_elements_text(u.tags_json::jsonb)),
					u.published_at, u.injection_risk
				FROM unnest(
					$4::text[], $5::text[],
					$6::int[], $7::int[], $8::text[], $9::text[], $10::text[], $11::text[],
					$12::text[], $13::text[],
					$14::text[], $15::float8[], $16::uuid[], $17::text[], $18::text[], $19::timestamptz[], $20::text[]
				) AS u(
					source_kind, source_rev,
					chunk_index, parent_chunk_index, block_type, heading_path, content, anchor_meta,
					simple_terms, english_terms,
					lifecycle_status, authority_score, acl_scope_id, allowed_principals_json, tags_json, published_at, injection_risk
				)
				ON CONFLICT (space_id, source_provider, source_uri, chunk_index)
				DO UPDATE SET
					source_kind = EXCLUDED.source_kind,
					source_rev = EXCLUDED.source_rev,
					parent_chunk_index = EXCLUDED.parent_chunk_index,
					block_type = EXCLUDED.block_type,
					heading_path = EXCLUDED.heading_path,
					content = EXCLUDED.content,
					anchor_meta = EXCLUDED.anchor_meta,
					embedding = NULL,
					embedding_dim = NULL,
					embedding_model = '',
					search_tokens = EXCLUDED.search_tokens,
					lifecycle_status = EXCLUDED.lifecycle_status,
					authority_score = EXCLUDED.authority_score,
					acl_scope_id = EXCLUDED.acl_scope_id,
					allowed_principals = EXCLUDED.allowed_principals,
					tags = EXCLUDED.tags,
					published_at = EXCLUDED.published_at,
					injection_risk = EXCLUDED.injection_risk,
					created_at = now()
			`,
				spaceID, provider, sourceURI,
				sourceKinds, sourceRevs,
				chunkIndexes, parentIndexes, blockTypes, headingPaths, contents, anchorMetas,
				simpleTerms, englishTerms,
				lifecycleStatuses, authorityScores, aclScopeIDs, allowedPrincipalsJSON, tagsJSONs, publishedAts, injectionRisks,
			)
		}
	}

	br := tx.SendBatch(ctx, &batch)
	if _, err := br.Exec(); err != nil {
		_ = br.Close()
		return 0, fmt.Errorf("ragpgvector: delete prior chunks: %w", err)
	}
	if len(prepared) > 0 {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return 0, fmt.Errorf("ragpgvector: batch upsert %d chunks: %w", len(prepared), err)
		}
	}
	if err := br.Close(); err != nil {
		return 0, fmt.Errorf("ragpgvector: close replace batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("ragpgvector: commit replace tx: %w", err)
	}
	return len(prepared), nil
}

// UpsertChunk atomically upserts a single polymorphic chunk and returns its UUID.
func (s *Store) UpsertChunk(ctx context.Context, chunk contracts.ChunkRecord) (string, error) {
	if s == nil || s.pool == nil {
		return "", nil
	}
	if _, err := uuid.Parse(strings.TrimSpace(chunk.SpaceID)); err != nil {
		return "", fmt.Errorf("%w: invalid space_id", ErrInvalidInput)
	}
	anchorJSON, err := marshalAnchorMap(chunk.AnchorMeta)
	if err != nil {
		return "", fmt.Errorf("ragpgvector: marshal anchor_meta: %w", err)
	}
	simpleTerms := chunk.SimpleTerms
	englishTerms := chunk.EnglishTerms
	if simpleTerms == "" && englishTerms == "" {
		ftsSource := strings.TrimSpace(strings.Join([]string{chunk.HeadingPath, chunk.Content}, " "))
		parts := db.SplitSearchQuery(ftsSource)
		simpleTerms = parts.SimpleTerms
		englishTerms = parts.EnglishTerms
	}
	parentIdx := chunk.ParentChunkIndex
	if parentIdx == 0 && chunk.ChunkIndex == 0 {
		parentIdx = -1
	}
	gov := resolveChunkGovernanceFields(strings.TrimSpace(chunk.SpaceID), chunk)

	var chunkID string
	err = s.pool.QueryRow(ctx, `
		INSERT INTO document_chunks (
			space_id, source_provider, source_kind, source_uri, source_rev,
			chunk_index, parent_chunk_index, heading_path, content, anchor_meta, search_tokens,
			lifecycle_status, authority_score, acl_scope_id, allowed_principals, tags, published_at, injection_risk
		)
		VALUES (
			$1::uuid, $2, $3, $4, $5,
			$6, $7, $8, $9, $10::jsonb,
			to_tsvector('simple', $11) || to_tsvector('english', $12),
			$13, $14, $15::uuid, $16::text[], $17::text[], $18, $19
		)
		ON CONFLICT (space_id, source_provider, source_uri, chunk_index)
		DO UPDATE SET
			source_kind = EXCLUDED.source_kind,
			source_rev = EXCLUDED.source_rev,
			parent_chunk_index = EXCLUDED.parent_chunk_index,
			heading_path = EXCLUDED.heading_path,
			content = EXCLUDED.content,
			anchor_meta = EXCLUDED.anchor_meta,
			search_tokens = EXCLUDED.search_tokens,
			lifecycle_status = EXCLUDED.lifecycle_status,
			authority_score = EXCLUDED.authority_score,
			acl_scope_id = EXCLUDED.acl_scope_id,
			allowed_principals = EXCLUDED.allowed_principals,
			tags = EXCLUDED.tags,
			published_at = EXCLUDED.published_at,
			injection_risk = EXCLUDED.injection_risk,
			created_at = now()
		RETURNING id::text
	`,
		chunk.SpaceID, chunk.SourceProvider, chunk.SourceKind, chunk.SourceURI, chunk.SourceRev,
		chunk.ChunkIndex, parentIdx, chunk.HeadingPath, chunk.Content, anchorJSON,
		simpleTerms, englishTerms,
		gov.lifecycleStatus, gov.authorityScore, gov.aclScopeID, gov.allowedPrincipals, gov.tags, gov.publishedAt, gov.injectionRisk,
	).Scan(&chunkID)
	if err != nil {
		return "", fmt.Errorf("ragpgvector: upsert chunk: %w", err)
	}
	return chunkID, nil
}

var bulkStageColumns = []string{
	"space_id",
	"source_provider",
	"source_kind",
	"source_uri",
	"source_rev",
	"chunk_index",
	"parent_chunk_index",
	"heading_path",
	"content",
	"anchor_meta",
	"simple_terms",
	"english_terms",
	"lifecycle_status",
	"authority_score",
	"acl_scope_id",
	"allowed_principals",
	"tags",
	"published_at",
	"injection_risk",
}

// BulkReplaceChunks atomically deletes deleteURIs (if any) and COPY-loads chunks via a
// transaction-scoped staging table with dual-track FTS (`simple` || `english`).
func (s *Store) BulkReplaceChunks(ctx context.Context, spaceID, provider string, deleteURIs []string, chunks []contracts.ChunkRecord) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if s == nil || s.pool == nil || (len(deleteURIs) == 0 && len(chunks) == 0) {
		return 0, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("ragpgvector: begin bulk replace tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if len(deleteURIs) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM document_chunks
			WHERE space_id = $1::uuid
			  AND source_provider = $2
			  AND source_uri = ANY($3::text[])
		`, spaceID, provider, deleteURIs); err != nil {
			return 0, fmt.Errorf("ragpgvector: delete prior bulk URIs: %w", err)
		}
	}

	var copied int64
	if len(chunks) > 0 {
		if _, err := tx.Exec(ctx, `
			CREATE TEMP TABLE IF NOT EXISTS _rag_chunk_stage (
				space_id           UUID NOT NULL,
				source_provider    TEXT NOT NULL,
				source_kind        TEXT NOT NULL,
				source_uri         TEXT NOT NULL,
				source_rev         TEXT NOT NULL,
				chunk_index        INT NOT NULL,
				parent_chunk_index INT NOT NULL,
				heading_path       TEXT NOT NULL,
				content            TEXT NOT NULL,
				anchor_meta        JSONB NOT NULL,
				simple_terms       TEXT NOT NULL,
				english_terms      TEXT NOT NULL,
				lifecycle_status   TEXT NOT NULL,
				authority_score    DOUBLE PRECISION NOT NULL,
				acl_scope_id       UUID,
				allowed_principals TEXT[] NOT NULL,
				tags               TEXT[] NOT NULL,
				published_at       TIMESTAMPTZ,
				injection_risk     TEXT NOT NULL
			) ON COMMIT DROP
		`); err != nil {
			return 0, fmt.Errorf("ragpgvector: create temp chunk stage: %w", err)
		}
		if _, err := tx.Exec(ctx, `TRUNCATE _rag_chunk_stage`); err != nil {
			return 0, fmt.Errorf("ragpgvector: truncate temp chunk stage: %w", err)
		}

		copyRows := make([][]any, len(chunks))
		for i, ch := range chunks {
			anchorJSON, mErr := marshalAnchorMap(ch.AnchorMeta)
			if mErr != nil {
				return 0, fmt.Errorf("ragpgvector: marshal bulk anchor_meta: %w", mErr)
			}
			simpleTerms := ch.SimpleTerms
			englishTerms := ch.EnglishTerms
			if simpleTerms == "" && englishTerms == "" {
				parts := db.SplitSearchQuery(strings.TrimSpace(ch.HeadingPath + " " + ch.Content))
				simpleTerms = parts.SimpleTerms
				englishTerms = parts.EnglishTerms
			}
			spID := ch.SpaceID
			if spID == "" {
				spID = spaceID
			}
			prov := ch.SourceProvider
			if prov == "" {
				prov = provider
			}
			parentIdx := ch.ParentChunkIndex
			if parentIdx == 0 && ch.ChunkIndex == 0 {
				parentIdx = -1
			}
			gov := resolveChunkGovernanceFields(spID, ch)
			copyRows[i] = []any{
				spID, prov, ch.SourceKind, ch.SourceURI, ch.SourceRev,
				ch.ChunkIndex, parentIdx, ch.HeadingPath, ch.Content, anchorJSON,
				simpleTerms, englishTerms,
				gov.lifecycleStatus, gov.authorityScore, gov.aclScopeID, gov.allowedPrincipals, gov.tags, gov.publishedAt, gov.injectionRisk,
			}
		}

		copied, err = tx.CopyFrom(
			ctx,
			pgx.Identifier{"_rag_chunk_stage"},
			bulkStageColumns,
			pgx.CopyFromRows(copyRows),
		)
		if err != nil {
			return 0, fmt.Errorf("ragpgvector: copy chunks into stage: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO document_chunks (
				space_id, source_provider, source_kind, source_uri, source_rev,
				chunk_index, parent_chunk_index, heading_path, content, anchor_meta, search_tokens,
				lifecycle_status, authority_score, acl_scope_id, allowed_principals, tags, published_at, injection_risk
			)
			SELECT
				space_id, source_provider, source_kind, source_uri, source_rev,
				chunk_index, parent_chunk_index, heading_path, content, anchor_meta,
				to_tsvector('simple', simple_terms) || to_tsvector('english', english_terms),
				lifecycle_status, authority_score, acl_scope_id, allowed_principals, tags, published_at, injection_risk
			FROM _rag_chunk_stage
			ON CONFLICT (space_id, source_provider, source_uri, chunk_index)
			DO UPDATE SET
				source_kind = EXCLUDED.source_kind,
				source_rev = EXCLUDED.source_rev,
				parent_chunk_index = EXCLUDED.parent_chunk_index,
				heading_path = EXCLUDED.heading_path,
				content = EXCLUDED.content,
				anchor_meta = EXCLUDED.anchor_meta,
				search_tokens = EXCLUDED.search_tokens,
				lifecycle_status = EXCLUDED.lifecycle_status,
				authority_score = EXCLUDED.authority_score,
				acl_scope_id = EXCLUDED.acl_scope_id,
				allowed_principals = EXCLUDED.allowed_principals,
				tags = EXCLUDED.tags,
				published_at = EXCLUDED.published_at,
				injection_risk = EXCLUDED.injection_risk,
				created_at = now()
		`); err != nil {
			return 0, fmt.Errorf("ragpgvector: flush staged chunks: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("ragpgvector: commit bulk replace tx: %w", err)
	}
	return int(copied), nil
}

// UpdateLifecycleByDoc updates lifecycle_status, authority_score, and optional published_at
// for all chunks matching a governed KB document (by URI list, file_id, or rel_path).
func (s *Store) UpdateLifecycleByDoc(
	ctx context.Context,
	spaceID, fileID, relPath string,
	uris []string,
	lifecycleStatus string,
	authorityScore float64,
	publishedAt *time.Time,
) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	spaceID = strings.TrimSpace(spaceID)
	fileID = strings.TrimSpace(fileID)
	relPath = strings.TrimLeft(strings.TrimSpace(relPath), "/")
	normURIs := normalizeStringList(uris)
	if spaceID == "" || (fileID == "" && relPath == "" && len(normURIs) == 0) {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE document_chunks
		SET lifecycle_status = $2,
		    authority_score = CASE
		        WHEN $2 = 'published' AND authority_score > $3 THEN authority_score
		        ELSE $3
		    END,
		    published_at = COALESCE($4::timestamptz, published_at)
		WHERE space_id = $1::uuid
		  AND (
		      (cardinality($5::text[]) > 0 AND source_uri = ANY($5::text[]))
		      OR ($6 <> '' AND (anchor_meta->>'file_id' = $6 OR source_uri LIKE '%' || $6))
		      OR ($7 <> '' AND anchor_meta->>'rel_path' = $7)
		  )
	`, spaceID, lifecycleStatus, authorityScore, publishedAt, normURIs, fileID, relPath)
	if err != nil {
		return 0, fmt.Errorf("ragpgvector: update lifecycle_status: %w", err)
	}
	return tag.RowsAffected(), nil
}

// UpdateAllowedPrincipalsByDoc atomically updates allowed_principals (and mirrors it into
// anchor_meta.allowed_principals) for instant ACL revocation or reprojection.
func (s *Store) UpdateAllowedPrincipalsByDoc(
	ctx context.Context,
	spaceID, fileID, relPath string,
	uris []string,
	principals []string,
) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	spaceID = strings.TrimSpace(spaceID)
	fileID = strings.TrimSpace(fileID)
	relPath = strings.TrimLeft(strings.TrimSpace(relPath), "/")
	normURIs := normalizeStringList(uris)
	if spaceID == "" || (fileID == "" && relPath == "" && len(normURIs) == 0) {
		return 0, nil
	}
	normPrincipals := normalizeStringList(principals)
	if normPrincipals == nil {
		normPrincipals = []string{}
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE document_chunks
		SET allowed_principals = $2::text[],
		    anchor_meta = jsonb_set(COALESCE(anchor_meta, '{}'::jsonb), '{allowed_principals}', to_jsonb($2::text[]), true)
		WHERE space_id = $1::uuid
		  AND (
		      (cardinality($3::text[]) > 0 AND source_uri = ANY($3::text[]))
		      OR ($4 <> '' AND (anchor_meta->>'file_id' = $4 OR source_uri LIKE '%' || $4))
		      OR ($5 <> '' AND anchor_meta->>'rel_path' = $5)
		  )
	`, spaceID, normPrincipals, normURIs, fileID, relPath)
	if err != nil {
		return 0, fmt.Errorf("ragpgvector: update allowed_principals: %w", err)
	}
	return tag.RowsAffected(), nil
}

// DeleteByURIs removes all chunks for the specified URIs and returns the count of distinct URIs removed.
func (s *Store) DeleteByURIs(ctx context.Context, spaceID, provider string, uris []string) (int, error) {
	if s == nil || s.pool == nil || len(uris) == 0 {
		return 0, nil
	}
	var distinctDeleted int
	err := s.pool.QueryRow(ctx, `
		WITH deleted AS (
			DELETE FROM document_chunks
			WHERE space_id = $1::uuid
			  AND source_provider = $2
			  AND source_uri = ANY($3::text[])
			RETURNING source_uri
		)
		SELECT COUNT(DISTINCT source_uri)::int FROM deleted
	`, spaceID, provider, uris).Scan(&distinctDeleted)
	if err != nil {
		return 0, fmt.Errorf("ragpgvector: delete by URIs: %w", err)
	}
	return distinctDeleted, nil
}

// DeleteByRelPathSubtree removes all chunks whose anchor_meta.rel_path matches relPathPrefix
// or lies inside that folder subtree.
func (s *Store) DeleteByRelPathSubtree(ctx context.Context, spaceID, provider, relPathPrefix string) (int, error) {
	clean := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(relPathPrefix), "/"), "/")
	if s == nil || s.pool == nil || clean == "" {
		return 0, nil
	}
	prefixLike := escapeLikePrefix(clean) + "/%"
	var distinctDeleted int
	err := s.pool.QueryRow(ctx, `
		WITH deleted AS (
			DELETE FROM document_chunks
			WHERE space_id = $1::uuid
			  AND source_provider = $2
			  AND (anchor_meta->>'rel_path' = $3 OR anchor_meta->>'rel_path' LIKE $4 ESCAPE '\')
			RETURNING source_uri
		)
		SELECT COUNT(DISTINCT source_uri)::int FROM deleted
	`, spaceID, provider, clean, prefixLike).Scan(&distinctDeleted)
	if err != nil {
		return 0, fmt.Errorf("ragpgvector: delete by rel_path subtree: %w", err)
	}
	return distinctDeleted, nil
}

// DeleteByURIPrefix deletes all chunks matching a LIKE prefix for (space_id, provider, optional kind).
func (s *Store) DeleteByURIPrefix(ctx context.Context, spaceID, provider, sourceKind, uriPrefix string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	if sourceKind != "" {
		_, err := s.pool.Exec(ctx, `
			DELETE FROM document_chunks
			WHERE space_id = $1::uuid
			  AND source_provider = $2
			  AND source_kind = $3
			  AND source_uri LIKE $4
		`, spaceID, provider, sourceKind, uriPrefix)
		return err
	}
	_, err := s.pool.Exec(ctx, `
		DELETE FROM document_chunks
		WHERE space_id = $1::uuid
		  AND source_provider = $2
		  AND source_uri LIKE $3
	`, spaceID, provider, uriPrefix)
	return err
}

// DeleteByProvider purges all chunks in spaceID for provider (or all providers when provider is empty).
func (s *Store) DeleteByProvider(ctx context.Context, spaceID, provider string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	if strings.TrimSpace(provider) == "" {
		_, err := s.pool.Exec(ctx, `DELETE FROM document_chunks WHERE space_id = $1::uuid`, spaceID)
		return err
	}
	_, err := s.pool.Exec(ctx, `
		DELETE FROM document_chunks
		WHERE space_id = $1::uuid AND source_provider = $2
	`, spaceID, provider)
	return err
}

// DeleteByMeta purges chunks matching any URI LIKE prefix or an anchor_meta JSON key/value.
func (s *Store) DeleteByMeta(ctx context.Context, spaceID, provider string, uriPrefixes []string, metaKey, metaVal string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	if metaKey != "" {
		if err := db.ValidateIdentifier(metaKey); err != nil {
			return fmt.Errorf("ragpgvector: invalid meta key: %w", err)
		}
	}
	var conds []string
	args := []any{spaceID, provider}
	for _, p := range uriPrefixes {
		if p == "" {
			continue
		}
		args = append(args, p)
		conds = append(conds, fmt.Sprintf("source_uri LIKE $%d", len(args)))
	}
	if metaKey != "" && metaVal != "" {
		args = append(args, metaKey, metaVal)
		conds = append(conds, fmt.Sprintf("anchor_meta->>$%d = $%d", len(args)-1, len(args)))
	}
	if len(conds) == 0 {
		return nil
	}
	sqlStr := `DELETE FROM document_chunks WHERE space_id = $1::uuid AND source_provider = $2 AND (` + strings.Join(conds, " OR ") + `)`
	_, err := s.pool.Exec(ctx, sqlStr, args...)
	return err
}

// RewriteRelPath updates anchor_meta.rel_path for a single moved VFS file.
func (s *Store) RewriteRelPath(ctx context.Context, spaceID, provider, sourceURI, oldRelPath, newRelPath string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE document_chunks
		SET anchor_meta = jsonb_set(COALESCE(anchor_meta, '{}'::jsonb), '{rel_path}', to_jsonb($3::text), true)
		WHERE space_id = $1::uuid AND source_provider = $2
		  AND (source_uri = $4 OR ($5 <> '' AND anchor_meta->>'rel_path' = $5))
	`, spaceID, provider, newRelPath, sourceURI, oldRelPath)
	return err
}

// RewriteRelPathSubtree rewrites anchor_meta.rel_path for all chunks under a moved folder subtree.
func (s *Store) RewriteRelPathSubtree(ctx context.Context, spaceID, provider, oldPrefix, newPrefix string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	srcPrefixLike := escapeLikePrefix(oldPrefix) + "/%"
	_, err := s.pool.Exec(ctx, `
		UPDATE document_chunks
		SET anchor_meta = jsonb_set(
			COALESCE(anchor_meta, '{}'::jsonb),
			'{rel_path}',
			to_jsonb(($3 || substr(anchor_meta->>'rel_path', char_length($2) + 1))::text),
			true
		)
		WHERE space_id = $1::uuid
		  AND source_provider = $5
		  AND (anchor_meta->>'rel_path' = $2 OR anchor_meta->>'rel_path' LIKE $4 ESCAPE '\')
	`, spaceID, oldPrefix, newPrefix, srcPrefixLike, provider)
	return err
}

// ListSourceChunks returns ordered chunks for a single (space_id, provider, source_uri).
func (s *Store) ListSourceChunks(ctx context.Context, spaceID, provider, sourceURI string) ([]contracts.ChunkRecord, error) {
	if s == nil || s.pool == nil {
		return []contracts.ChunkRecord{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT chunk_index, parent_chunk_index, block_type, heading_path, content, anchor_meta
		FROM document_chunks
		WHERE space_id = $1::uuid AND source_provider = $2 AND source_uri = $3
		ORDER BY chunk_index ASC
	`, spaceID, provider, sourceURI)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]contracts.ChunkRecord, 0)
	for rows.Next() {
		var rec contracts.ChunkRecord
		var anchorRaw []byte
		if err := rows.Scan(&rec.ChunkIndex, &rec.ParentChunkIndex, &rec.BlockType, &rec.HeadingPath, &rec.Content, &anchorRaw); err != nil {
			continue
		}
		rec.SpaceID = spaceID
		rec.SourceProvider = provider
		rec.SourceURI = sourceURI
		rec.AnchorMeta = decodeAnchorMap(anchorRaw)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// LookupFirstByURIs returns the first indexed chunk matching any URI in uris within spaceID.
func (s *Store) LookupFirstByURIs(ctx context.Context, spaceID string, uris []string) (contracts.ChunkRecord, bool) {
	if s == nil || s.pool == nil || len(uris) == 0 {
		return contracts.ChunkRecord{}, false
	}
	var rec contracts.ChunkRecord
	var anchorRaw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT source_uri, source_rev, heading_path, content, COALESCE(anchor_meta, '{}'::jsonb)
		FROM document_chunks
		WHERE space_id = $1::uuid AND source_uri = ANY($2::text[])
		ORDER BY chunk_index ASC
		LIMIT 1
	`, spaceID, uris).Scan(&rec.SourceURI, &rec.SourceRev, &rec.HeadingPath, &rec.Content, &anchorRaw)
	if err != nil {
		return contracts.ChunkRecord{}, false
	}
	rec.SpaceID = spaceID
	rec.AnchorMeta = decodeAnchorMap(anchorRaw)
	return rec, true
}

// ListByURIs returns up to limit chunks matching any URI in uris within spaceID.
func (s *Store) ListByURIs(ctx context.Context, spaceID string, uris []string, limit int) ([]contracts.ChunkRecord, error) {
	if s == nil || s.pool == nil || len(uris) == 0 {
		return []contracts.ChunkRecord{}, nil
	}
	if limit <= 0 {
		limit = 48
	}
	rows, err := s.pool.Query(ctx, `
		SELECT source_uri, source_rev, heading_path, content, COALESCE(anchor_meta, '{}'::jsonb)
		FROM document_chunks
		WHERE space_id = $1::uuid
		  AND source_uri = ANY($2::text[])
		ORDER BY source_uri ASC, chunk_index ASC
		LIMIT $3
	`, spaceID, uris, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]contracts.ChunkRecord, 0)
	for rows.Next() {
		var rec contracts.ChunkRecord
		var anchorRaw []byte
		if err := rows.Scan(&rec.SourceURI, &rec.SourceRev, &rec.HeadingPath, &rec.Content, &anchorRaw); err != nil {
			continue
		}
		rec.SpaceID = spaceID
		rec.AnchorMeta = decodeAnchorMap(anchorRaw)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ListVFSFileChunks returns up to limit refined VFS chunks matching fileID or relPath in spaceID.
func (s *Store) ListVFSFileChunks(ctx context.Context, spaceID, fileID, relPath string, limit int) ([]contracts.ChunkRecord, error) {
	if s == nil || s.pool == nil {
		return []contracts.ChunkRecord{}, nil
	}
	if strings.TrimSpace(fileID) == "" && strings.TrimSpace(relPath) == "" {
		return []contracts.ChunkRecord{}, nil
	}
	if limit <= 0 {
		limit = 12
	}
	rows, err := s.pool.Query(ctx, `
		SELECT content, source_uri, COALESCE(anchor_meta, '{}'::jsonb)
		FROM document_chunks
		WHERE space_id = $1::uuid
		  AND source_provider = 'vfs'
		  AND (
			($2 <> '' AND (source_uri LIKE '%' || $2 || '%' OR anchor_meta->>'file_id' = $2))
			OR ($3 <> '' AND (source_uri LIKE '%' || $3 OR anchor_meta->>'rel_path' = $3))
		  )
		ORDER BY chunk_index ASC
		LIMIT $4
	`, spaceID, fileID, relPath, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]contracts.ChunkRecord, 0)
	for rows.Next() {
		var rec contracts.ChunkRecord
		var anchorRaw []byte
		if err := rows.Scan(&rec.Content, &rec.SourceURI, &anchorRaw); err != nil {
			continue
		}
		rec.SpaceID = spaceID
		rec.SourceProvider = "vfs"
		rec.AnchorMeta = decodeAnchorMap(anchorRaw)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// EnsureHNSWIndex creates a model- and dimension-isolated partial HNSW index concurrently
// with in-process semaphore + PostgreSQL advisory lock serialization and 40P01 retry.
func (s *Store) EnsureHNSWIndex(ctx context.Context, indexName, embeddingModel string, embeddingDim int, leaseFn contracts.MemoryLeaseFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ddl, err := BuildHNSWIndexDDL(HNSWIndexSpec{
		IndexName:      indexName,
		TableName:      TableName,
		EmbeddingModel: embeddingModel,
		EmbeddingDim:   embeddingDim,
	})
	if err != nil {
		return err
	}
	ddlPool := s.ddlPool()
	if s == nil || ddlPool == nil {
		return nil
	}
	if !s.HasPGVector(ctx) {
		return nil
	}
	if _, already := s.ensuredIndexes.Load(indexName); already {
		return nil
	}

	var isValid bool
	checkErr := ddlPool.QueryRow(ctx, `
		SELECT i.indisvalid
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = $1 AND n.nspname = current_schema()
	`, indexName).Scan(&isValid)
	if checkErr == nil && isValid {
		s.ensuredIndexes.Store(indexName, struct{}{})
		return nil
	}

	select {
	case hnswDDLSem <- struct{}{}:
		defer func() { <-hnswDDLSem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	maintMem := "256MB"
	if leaseFn != nil {
		release, acqErr := leaseFn(ctx, 0)
		if acqErr != nil {
			return acqErr
		}
		if release != nil {
			defer release()
		}
	} else if s.admission != nil {
		lease, acqErr := s.admission.Acquire(ctx, memory.KindHNSW, 0)
		if acqErr != nil {
			return acqErr
		}
		defer lease.Release()
		maintMem = s.admission.MaintenanceWorkMem()
	}

	conn, err := ddlPool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("ragpgvector: acquire direct conn for HNSW index: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", hnswAdvisoryLockKey); err != nil {
		return fmt.Errorf("ragpgvector: acquire HNSW DDL advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, "RESET lock_timeout")
		_, _ = conn.Exec(unlockCtx, "RESET maintenance_work_mem")
		if _, unlockErr := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", hnswAdvisoryLockKey); unlockErr != nil {
			_ = conn.Conn().Close(unlockCtx)
		}
	}()

	var validNow bool
	if err := conn.QueryRow(ctx, `
		SELECT i.indisvalid
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = $1 AND n.nspname = current_schema()
	`, indexName).Scan(&validNow); err == nil && validNow {
		s.ensuredIndexes.Store(indexName, struct{}{})
		return nil
	}

	if _, err := conn.Exec(ctx, "SET maintenance_work_mem = '"+maintMem+"'"); err != nil {
		return fmt.Errorf("ragpgvector: set maintenance_work_mem: %w", err)
	}
	if _, err := conn.Exec(ctx, "SET lock_timeout = '5s'"); err != nil {
		return fmt.Errorf("ragpgvector: set lock_timeout: %w", err)
	}

	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if _, err := conn.Exec(ctx, ddl); err != nil {
			lastErr = err
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "40P01" && attempt < maxAttempts {
				dropInvalidIndexIfPresent(ctx, conn, indexName)
				backoff := time.Duration(attempt) * 100 * time.Millisecond
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return fmt.Errorf("ragpgvector: build HNSW index %s: %w", indexName, err)
		}
		s.ensuredIndexes.Store(indexName, struct{}{})
		return nil
	}
	return fmt.Errorf("ragpgvector: build HNSW index %s: %w", indexName, lastErr)
}

func dropInvalidIndexIfPresent(ctx context.Context, conn *pgxpool.Conn, indexName string) {
	if err := db.ValidateIdentifier(indexName); err != nil {
		return
	}
	var isValid bool
	err := conn.QueryRow(ctx, `
		SELECT i.indisvalid
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = $1 AND n.nspname = current_schema()
	`, indexName).Scan(&isValid)
	if err == nil && !isValid {
		_, _ = conn.Exec(ctx, "DROP INDEX IF EXISTS "+indexName)
	}
}
