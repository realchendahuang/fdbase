package ragpgvector

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/platform/db"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// Search executes permission-first dual-track FTS or single-SQL RRF hybrid search over document_chunks.
// By default, SQL pre-filters on:
//   allowed_principals && $caller_principals::text[] AND lifecycle_status = 'published'
// and weights RRF scores by authority_score * (0.85 + 0.15 * exp(-delta_t / 180d)).
func (s *Store) Search(ctx context.Context, in contracts.ChunkSearchQuery) ([]contracts.ChunkSearchHit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil || s.pool == nil {
		return []contracts.ChunkSearchHit{}, nil
	}
	allowedSpaces, err := normalizeUUIDList(in.AllowedSpaceIDs)
	if err != nil {
		return nil, err
	}
	if len(allowedSpaces) == 0 {
		return []contracts.ChunkSearchHit{}, nil
	}

	topK := in.TopK
	if topK <= 0 {
		topK = defaultSearchTopK
	}
	if topK > maxSearchTopK {
		topK = maxSearchTopK
	}
	candLimit := in.CandidateLimit
	if candLimit <= 0 {
		candLimit = defaultCandidateLimit
	}
	if candLimit > 500 {
		candLimit = 500
	}
	if candLimit < topK {
		candLimit = topK
	}
	rrfK := in.RRFK
	if rrfK <= 0 {
		rrfK = defaultRRFK
	}
	efSearch := in.EfSearch
	if efSearch <= 0 {
		efSearch = defaultHNSWEfSearch
	}

	// Resolve caller principals: prefer CallerPrincipals, fallback to AllowedPrincipals,
	// and when both are nil default to space-level principals ['space:<id>'] so
	// allowed_principals && $caller_principals::text[] is ALWAYS enforced in SQL
	// (fail-closed for restricted docs while staying compatible with public space docs).
	var callerPrincipals []string
	switch {
	case in.CallerPrincipals != nil:
		callerPrincipals = normalizeStringList(in.CallerPrincipals)
		if len(callerPrincipals) == 0 {
			return []contracts.ChunkSearchHit{}, nil
		}
	case in.AllowedPrincipals != nil:
		callerPrincipals = normalizeStringList(in.AllowedPrincipals)
		if len(callerPrincipals) == 0 {
			return []contracts.ChunkSearchHit{}, nil
		}
	default:
		callerPrincipals = make([]string, len(allowedSpaces))
		for i, sid := range allowedSpaces {
			callerPrincipals[i] = "space:" + sid
		}
	}

	lifecycleStatuses := normalizeLowerStringList(in.LifecycleStatuses)
	if len(lifecycleStatuses) == 0 {
		lifecycleStatuses = []string{"published"}
	}

	providers := normalizeStringList(in.SourceProviders)
	kinds := normalizeStringList(in.SourceKinds)
	parts := db.SplitSearchQuery(in.Query)

	var hits []contracts.ChunkSearchHit
	if len(in.QueryEmbedding) == 0 || !s.HasPGVector(ctx) {
		if parts.IsEmpty() {
			return []contracts.ChunkSearchHit{}, nil
		}
		hits, err = s.searchLexicalOnly(
			ctx, allowedSpaces, callerPrincipals, lifecycleStatuses,
			in.ExcludeHighInjectionRisk, providers, kinds, parts, topK, candLimit, rrfK,
		)
	} else {
		hits, err = s.searchHybridRRF(
			ctx, allowedSpaces, callerPrincipals, lifecycleStatuses,
			in.ExcludeHighInjectionRisk, providers, kinds, parts, in, topK, candLimit, rrfK, efSearch,
		)
	}
	if err != nil {
		return nil, err
	}

	// Single-query ACL-safe parent chunk expansion when requested.
	if in.ExpandParent && len(hits) > 0 {
		if expErr := s.expandParentChunks(ctx, hits, callerPrincipals, lifecycleStatuses, in.ExcludeHighInjectionRisk); expErr != nil {
			return nil, expErr
		}
	}

	// Optional thin post-retrieval reranking hook.
	if in.Reranker != nil && len(hits) > 0 {
		reranked, rErr := in.Reranker.Rerank(ctx, in.Query, hits)
		if rErr != nil {
			return nil, fmt.Errorf("ragpgvector: rerank hits: %w", rErr)
		}
		hits = reranked
	}

	// Emit kb.gap.detected on 0-hit or low-confidence retrieval when EventBus is attached.
	s.maybeEmitKnowledgeGap(ctx, allowedSpaces[0], in.Query, hits)

	return hits, nil
}

func (s *Store) maybeEmitKnowledgeGap(ctx context.Context, spaceID, query string, hits []contracts.ChunkSearchHit) {
	q := strings.TrimSpace(query)
	if q == "" || spaceID == "" {
		return
	}
	bus, threshold := s.resolveEventBus()
	if bus == nil {
		return
	}
	if len(hits) > 0 && hits[0].Score >= threshold {
		return
	}
	gapID := uuid.NewString()
	payload := extsdk.KBGapDetectedPayload{
		SpaceID:   spaceID,
		GapID:     gapID,
		Query:     q,
		MissCount: 1,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = bus.Publish(ctx, drivers.Event{
		SpecVersion: drivers.CloudEventsSpecVersion,
		ID:          uuid.NewString(),
		Type:        extsdk.EventKBGapDetected,
		Source:      "/modules/ragpgvector/search",
		SpaceID:     spaceID,
		Time:        time.Now().UTC(),
		Data:        raw,
	})
}

func (s *Store) searchLexicalOnly(
	ctx context.Context,
	allowedSpaces []string,
	callerPrincipals []string,
	lifecycleStatuses []string,
	excludeHighInjectionRisk bool,
	providers []string,
	kinds []string,
	parts db.SearchQueryParts,
	topK int,
	candLimit int,
	rrfK int,
) ([]contracts.ChunkSearchHit, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("ragpgvector: begin lexical search tx: %w", err)
	}
	defer tx.Rollback(ctx)

	b := db.NewBuilder()
	b.WriteString(`WITH lex_q AS (
    SELECT COALESCE(
        NULLIF(plainto_tsquery('simple', `)
	b.WriteArg(parts.SimpleTerms)
	b.WriteString(`), ''::tsquery) || NULLIF(plainto_tsquery('english', `)
	b.WriteArg(parts.EnglishTerms)
	b.WriteString(`), ''::tsquery),
        NULLIF(plainto_tsquery('simple', `)
	b.WriteArg(parts.SimpleTerms)
	b.WriteString(`), ''::tsquery),
        NULLIF(plainto_tsquery('english', `)
	b.WriteArg(parts.EnglishTerms)
	b.WriteString(`), ''::tsquery)
    ) AS q
),
lex_hits AS (
    SELECT d.id,
           ROW_NUMBER() OVER (ORDER BY ts_rank_cd(d.search_tokens, lex_q.q) DESC, d.created_at DESC) AS lex_rank
    FROM document_chunks d, lex_q
    WHERE lex_q.q IS NOT NULL
      AND d.space_id = ANY(`)
	b.WriteArg(allowedSpaces)
	b.WriteString(`::uuid[])
      AND d.allowed_principals && `)
	b.WriteArg(callerPrincipals)
	b.WriteString(`::text[]
      AND d.lifecycle_status = ANY(`)
	b.WriteArg(lifecycleStatuses)
	b.WriteString(`::text[])`)

	if excludeHighInjectionRisk {
		b.WriteString(` AND d.injection_risk <> 'high'`)
	}
	if len(providers) > 0 {
		b.WriteString(` AND d.source_provider = ANY(`)
		b.WriteArg(providers)
		b.WriteString(`::text[])`)
	}
	if len(kinds) > 0 {
		b.WriteString(` AND d.source_kind = ANY(`)
		b.WriteArg(kinds)
		b.WriteString(`::text[])`)
	}

	b.WriteString(` AND d.search_tokens @@ lex_q.q
    LIMIT `)
	b.WriteArg(candLimit)
	b.WriteString(`
)
SELECT c.id::text, c.space_id::text, c.source_provider, c.source_kind, c.source_uri, c.source_rev,
       c.chunk_index, c.parent_chunk_index, c.heading_path, c.content, c.anchor_meta,
       c.lifecycle_status, c.authority_score, c.injection_risk,
       ((1.0 / (`)
	b.WriteArg(rrfK)
	b.WriteString(` + l.lex_rank)) * c.authority_score * (0.85 + 0.15 * EXP(-GREATEST(EXTRACT(EPOCH FROM (now() - COALESCE(c.published_at, c.created_at))) / 86400.0, 0.0) / 180.0)))::float8 AS score
FROM lex_hits l
JOIN document_chunks c ON c.id = l.id
ORDER BY score DESC, c.created_at DESC
LIMIT `)
	b.WriteArg(topK)

	sqlStr, args := b.Build()

	var batch pgx.Batch
	batch.Queue(`SELECT set_config('statement_timeout', '30s', true)`)
	batch.Queue(sqlStr, args...)

	br := tx.SendBatch(ctx, &batch)
	if _, err := br.Exec(); err != nil {
		_ = br.Close()
		return nil, fmt.Errorf("ragpgvector: set search statement_timeout: %w", err)
	}
	rows, err := br.Query()
	if err != nil {
		_ = br.Close()
		return nil, fmt.Errorf("ragpgvector: lexical search query: %w", err)
	}
	hits, err := scanChunkSearchHits(rows)
	if err != nil {
		_ = br.Close()
		return nil, err
	}
	if err := br.Close(); err != nil {
		return nil, fmt.Errorf("ragpgvector: close lexical search batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("ragpgvector: commit lexical search tx: %w", err)
	}
	return hits, nil
}

func (s *Store) searchHybridRRF(
	ctx context.Context,
	allowedSpaces []string,
	callerPrincipals []string,
	lifecycleStatuses []string,
	excludeHighInjectionRisk bool,
	providers []string,
	kinds []string,
	parts db.SearchQueryParts,
	in contracts.ChunkSearchQuery,
	topK int,
	candLimit int,
	rrfK int,
	efSearch int,
) ([]contracts.ChunkSearchHit, error) {
	dim := in.EmbeddingDim
	if dim == 0 {
		dim = len(in.QueryEmbedding)
	}
	if dim != len(in.QueryEmbedding) {
		return nil, fmt.Errorf("%w: embedding_dim=%d does not match query_embedding length=%d", ErrInvalidInput, dim, len(in.QueryEmbedding))
	}
	if err := db.ValidateEmbeddingModel(in.EmbeddingModel); err != nil {
		return nil, err
	}
	if err := db.ValidateEmbeddingDim(dim); err != nil {
		return nil, err
	}
	vecLit, err := formatVectorLiteral(in.QueryEmbedding)
	if err != nil {
		return nil, err
	}

	sqlStr, args, err := buildGovernedHybridSearchSQL(
		in.EmbeddingModel, dim, candLimit, rrfK,
		vecLit, allowedSpaces, parts.SimpleTerms, topK, parts.EnglishTerms,
		callerPrincipals, lifecycleStatuses, excludeHighInjectionRisk,
		providers, kinds,
	)
	if err != nil {
		return nil, err
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("ragpgvector: begin hybrid search tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var batch pgx.Batch
	batch.Queue(`
		SELECT
			set_config('statement_timeout', '30s', true),
			set_config('plan_cache_mode', 'force_custom_plan', true),
			set_config('hnsw.iterative_scan', 'relaxed_order', true),
			set_config('hnsw.max_scan_tuples', '20000', true),
			set_config('hnsw.ef_search', $1, true)
	`, strconv.Itoa(efSearch))
	batch.Queue(sqlStr, args...)

	br := tx.SendBatch(ctx, &batch)
	if _, err := br.Exec(); err != nil {
		_ = br.Close()
		if isMissingPGVectorError(err) {
			s.pgVectorState.Store(2)
			_ = tx.Rollback(ctx)
			if parts.IsEmpty() {
				return []contracts.ChunkSearchHit{}, nil
			}
			return s.searchLexicalOnly(
				ctx, allowedSpaces, callerPrincipals, lifecycleStatuses,
				excludeHighInjectionRisk, providers, kinds, parts, topK, candLimit, rrfK,
			)
		}
		return nil, fmt.Errorf("ragpgvector: hybrid search preamble: %w", err)
	}
	rows, err := br.Query()
	if err != nil {
		_ = br.Close()
		if isMissingPGVectorError(err) {
			s.pgVectorState.Store(2)
			_ = tx.Rollback(ctx)
			if parts.IsEmpty() {
				return []contracts.ChunkSearchHit{}, nil
			}
			return s.searchLexicalOnly(
				ctx, allowedSpaces, callerPrincipals, lifecycleStatuses,
				excludeHighInjectionRisk, providers, kinds, parts, topK, candLimit, rrfK,
			)
		}
		return nil, fmt.Errorf("ragpgvector: hybrid search query: %w", err)
	}
	hits, err := scanChunkSearchHits(rows)
	if err != nil {
		_ = br.Close()
		return nil, err
	}
	if err := br.Close(); err != nil {
		return nil, fmt.Errorf("ragpgvector: close hybrid search batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("ragpgvector: commit hybrid search tx: %w", err)
	}
	return hits, nil
}

func buildGovernedHybridSearchSQL(
	embeddingModel string,
	embeddingDim int,
	candLimit int,
	rrfK int,
	vecLit string,
	allowedSpaces []string,
	simpleTerms string,
	topK int,
	englishTerms string,
	callerPrincipals []string,
	lifecycleStatuses []string,
	excludeHighInjectionRisk bool,
	providers []string,
	kinds []string,
) (string, []any, error) {
	modelLit, err := db.InlineEmbeddingModelLiteral(embeddingModel)
	if err != nil {
		return "", nil, err
	}
	if err := db.ValidateEmbeddingDim(embeddingDim); err != nil {
		return "", nil, err
	}

	args := []any{vecLit, allowedSpaces, simpleTerms, topK, englishTerms, callerPrincipals, lifecycleStatuses}
	var vecFilter, lexFilter strings.Builder
	vecFilter.WriteString(" AND allowed_principals && $6::text[] AND lifecycle_status = ANY($7::text[])")
	lexFilter.WriteString(" AND d.allowed_principals && $6::text[] AND d.lifecycle_status = ANY($7::text[])")

	if excludeHighInjectionRisk {
		vecFilter.WriteString(" AND injection_risk <> 'high'")
		lexFilter.WriteString(" AND d.injection_risk <> 'high'")
	}
	if len(providers) > 0 {
		args = append(args, providers)
		pIdx := len(args)
		fmt.Fprintf(&vecFilter, " AND source_provider = ANY($%d::text[])", pIdx)
		fmt.Fprintf(&lexFilter, " AND d.source_provider = ANY($%d::text[])", pIdx)
	}
	if len(kinds) > 0 {
		args = append(args, kinds)
		kIdx := len(args)
		fmt.Fprintf(&vecFilter, " AND source_kind = ANY($%d::text[])", kIdx)
		fmt.Fprintf(&lexFilter, " AND d.source_kind = ANY($%d::text[])", kIdx)
	}

	sqlStr := fmt.Sprintf(`WITH vec_hits AS (
    SELECT id, ROW_NUMBER() OVER () AS vec_rank FROM (
        SELECT id FROM document_chunks
        WHERE embedding_model = %s AND embedding_dim = %d AND space_id = ANY($2::uuid[])%s
        ORDER BY embedding::halfvec(%d) <=> $1::halfvec(%d)
        LIMIT %d
    ) v
),
lex_q AS (
    SELECT COALESCE(
        NULLIF(plainto_tsquery('simple', $3), ''::tsquery) || NULLIF(plainto_tsquery('english', $5), ''::tsquery),
        NULLIF(plainto_tsquery('simple', $3), ''::tsquery),
        NULLIF(plainto_tsquery('english', $5), ''::tsquery)
    ) AS q
),
lex_hits AS (
    SELECT d.id, ROW_NUMBER() OVER (ORDER BY ts_rank_cd(d.search_tokens, lex_q.q) DESC) AS lex_rank
    FROM document_chunks d, lex_q
    WHERE lex_q.q IS NOT NULL AND d.space_id = ANY($2::uuid[])%s AND d.search_tokens @@ lex_q.q
    LIMIT %d
),
rrf AS (
    SELECT COALESCE(v.id, l.id) AS id,
           COALESCE(1.0 / (%d + v.vec_rank), 0.0) + COALESCE(1.0 / (%d + l.lex_rank), 0.0) AS rrf_score
    FROM vec_hits v FULL OUTER JOIN lex_hits l ON v.id = l.id
)
SELECT c.id::text, c.space_id::text, c.source_provider, c.source_kind, c.source_uri, c.source_rev,
       c.chunk_index, c.parent_chunk_index, c.heading_path, c.content, c.anchor_meta,
       c.lifecycle_status, c.authority_score, c.injection_risk,
       (r.rrf_score * c.authority_score * (0.85 + 0.15 * EXP(-GREATEST(EXTRACT(EPOCH FROM (now() - COALESCE(c.published_at, c.created_at))) / 86400.0, 0.0) / 180.0)))::float8 AS score
FROM rrf r JOIN document_chunks c ON c.id = r.id
ORDER BY score DESC, c.created_at DESC LIMIT $4`,
		modelLit, embeddingDim, vecFilter.String(), embeddingDim, embeddingDim, candLimit,
		lexFilter.String(), candLimit,
		rrfK, rrfK,
	)
	return sqlStr, args, nil
}

// expandParentChunks fetches parent chunk contents for all hits with parent_chunk_index >= 0
// in a single IN / ANY query strictly respecting allowed_principals, lifecycle_status, and injection_risk.
func (s *Store) expandParentChunks(
	ctx context.Context,
	hits []contracts.ChunkSearchHit,
	callerPrincipals []string,
	lifecycleStatuses []string,
	excludeHighInjectionRisk bool,
) error {
	type parentKey struct {
		spaceID    string
		provider   string
		sourceURI  string
		chunkIndex int
	}

	spaceSet := make(map[string]struct{})
	uriSet := make(map[string]struct{})
	idxSet := make(map[int32]struct{})
	wanted := make(map[parentKey]struct{})

	for _, h := range hits {
		if h.ParentChunkIndex < 0 {
			continue
		}
		k := parentKey{
			spaceID:    h.SpaceID,
			provider:   h.SourceProvider,
			sourceURI:  h.SourceURI,
			chunkIndex: h.ParentChunkIndex,
		}
		wanted[k] = struct{}{}
		spaceSet[h.SpaceID] = struct{}{}
		uriSet[h.SourceURI] = struct{}{}
		idxSet[int32(h.ParentChunkIndex)] = struct{}{}
	}
	if len(wanted) == 0 {
		return nil
	}

	spaces := make([]string, 0, len(spaceSet))
	for sp := range spaceSet {
		spaces = append(spaces, sp)
	}
	uris := make([]string, 0, len(uriSet))
	for u := range uriSet {
		uris = append(uris, u)
	}
	idxs := make([]int32, 0, len(idxSet))
	for idx := range idxSet {
		idxs = append(idxs, idx)
	}

	sqlStr := `
		SELECT space_id::text, source_provider, source_uri, chunk_index, content
		FROM document_chunks
		WHERE space_id = ANY($1::uuid[])
		  AND source_uri = ANY($2::text[])
		  AND chunk_index = ANY($3::int[])
		  AND allowed_principals && $4::text[]
		  AND lifecycle_status = ANY($5::text[])`
	if excludeHighInjectionRisk {
		sqlStr += ` AND injection_risk <> 'high'`
	}

	rows, err := s.pool.Query(ctx, sqlStr, spaces, uris, idxs, callerPrincipals, lifecycleStatuses)
	if err != nil {
		return fmt.Errorf("ragpgvector: expand parent chunks: %w", err)
	}
	defer rows.Close()

	parentContent := make(map[parentKey]string, len(wanted))
	for rows.Next() {
		var (
			spID, prov, uri, content string
			cIdx                     int
		)
		if err := rows.Scan(&spID, &prov, &uri, &cIdx, &content); err != nil {
			return fmt.Errorf("ragpgvector: scan parent chunk: %w", err)
		}
		k := parentKey{spaceID: spID, provider: prov, sourceURI: uri, chunkIndex: cIdx}
		if _, ok := wanted[k]; ok {
			parentContent[k] = content
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("ragpgvector: iterate parent chunks: %w", err)
	}

	for i := range hits {
		if hits[i].ParentChunkIndex < 0 {
			continue
		}
		k := parentKey{
			spaceID:    hits[i].SpaceID,
			provider:   hits[i].SourceProvider,
			sourceURI:  hits[i].SourceURI,
			chunkIndex: hits[i].ParentChunkIndex,
		}
		if content, ok := parentContent[k]; ok {
			hits[i].ParentContent = content
		}
	}
	return nil
}

func normalizeLowerStringList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func scanChunkSearchHits(rows pgx.Rows) ([]contracts.ChunkSearchHit, error) {
	defer rows.Close()
	hits := make([]contracts.ChunkSearchHit, 0)
	for rows.Next() {
		var (
			hit       contracts.ChunkSearchHit
			anchorRaw []byte
		)
		if err := rows.Scan(
			&hit.ID, &hit.SpaceID, &hit.SourceProvider, &hit.SourceKind, &hit.SourceURI, &hit.SourceRev,
			&hit.ChunkIndex, &hit.ParentChunkIndex, &hit.HeadingPath, &hit.Content, &anchorRaw,
			&hit.LifecycleStatus, &hit.AuthorityScore, &hit.InjectionRisk, &hit.Score,
		); err != nil {
			return nil, fmt.Errorf("ragpgvector: scan search hit: %w", err)
		}
		hit.AnchorMeta = decodeAnchorMap(anchorRaw)
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ragpgvector: iterate search hits: %w", err)
	}
	return hits, nil
}
