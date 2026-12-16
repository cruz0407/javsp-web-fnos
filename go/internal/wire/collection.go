package wire

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// sqliteCollection backs httpsrv.CollectionStore with tasks.db's
// film_collection table and data/collection-rules.json, reproducing
// collection.py's evaluation and public payload byte-for-byte (the in-memory
// httpsrv.MemoryCollection is the reference; app_test asserts the two agree).
type sqliteCollection struct {
	app *App

	rulesMu    sync.Mutex
	rulesCache *httpsrv.CollectionRules
}

func (c *sqliteCollection) store() *tasks.TaskStore { return c.app.Tasks }

// Rules mirrors collection.load_rules (data/collection-rules.json, defaults on
// missing/invalid file; the file is re-read when the cache is dropped).
func (c *sqliteCollection) Rules() httpsrv.CollectionRules {
	c.rulesMu.Lock()
	defer c.rulesMu.Unlock()
	if c.rulesCache != nil {
		return *c.rulesCache
	}
	rules := c.app.Options.collectionRules()
	c.rulesCache = &rules
	return rules
}

// PublicRules mirrors collection.rules_public.
func (c *sqliteCollection) PublicRules() *httpsrv.OrderedMap { return c.Rules().Public() }

// nowISO mirrors collection._now (UTC, seconds precision, +00:00 offset).
func (c *sqliteCollection) nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05+00:00")
}

type collectionRow struct {
	manualState    string
	autoState      string
	autoRule       string
	autoReason     string
	autoConfidence *float64
	autoAt         string
	manualAt       string
	updatedAt      string
}

func (c *sqliteCollection) loadRow(ctx context.Context, key string) (*collectionRow, error) {
	db := c.store().DB()
	if db == nil {
		return nil, errors.New("tasks.db 不可用")
	}
	var row collectionRow
	var confidence sql.NullFloat64
	err := db.QueryRowContext(ctx,
		`SELECT manual_state, auto_state, auto_rule, auto_reason, auto_confidence, auto_at, manual_at, updated_at
		 FROM film_collection WHERE film_key=?`, key).
		Scan(&row.manualState, &row.autoState, &row.autoRule, &row.autoReason, &confidence, &row.autoAt, &row.manualAt, &row.updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if confidence.Valid {
		value := confidence.Float64
		row.autoConfidence = &value
	}
	return &row, nil
}

func (c *sqliteCollection) saveRow(ctx context.Context, key string, row *collectionRow) error {
	db := c.store().DB()
	if db == nil {
		return errors.New("tasks.db 不可用")
	}
	var confidence any
	if row.autoConfidence != nil {
		confidence = *row.autoConfidence
	}
	_, err := db.ExecContext(ctx, `INSERT INTO film_collection
		(film_key, manual_state, auto_state, auto_rule, auto_reason, auto_confidence, auto_at, manual_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(film_key) DO UPDATE SET
			manual_state=excluded.manual_state, auto_state=excluded.auto_state, auto_rule=excluded.auto_rule,
			auto_reason=excluded.auto_reason, auto_confidence=excluded.auto_confidence, auto_at=excluded.auto_at,
			manual_at=excluded.manual_at, updated_at=excluded.updated_at`,
		key, row.manualState, row.autoState, row.autoRule, row.autoReason, confidence, row.autoAt, row.manualAt, row.updatedAt)
	return err
}

// writeAuto mirrors collection's lazy automatic judgment write.
func (c *sqliteCollection) writeAuto(ctx context.Context, key string, result *httpsrv.OrderedMap, now string) (*collectionRow, error) {
	row, err := c.loadRow(ctx, key)
	if err != nil {
		return nil, err
	}
	if row == nil {
		row = &collectionRow{}
	}
	row.autoState = result.String("state")
	row.autoRule = result.String("rule")
	row.autoReason = result.String("reason")
	confidence := floatField(result, "confidence")
	row.autoConfidence = &confidence
	row.autoAt = now
	row.updatedAt = now
	if err := c.saveRow(ctx, key, row); err != nil {
		return nil, err
	}
	return row, nil
}

// floatField reads a numeric field as float64 (the ordered codec keeps parsed
// numbers as literals, evaluated results carry float64).
func floatField(m *httpsrv.OrderedMap, key string) float64 {
	value, ok := m.Get(key)
	if !ok || value == nil {
		return 0
	}
	switch t := value.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case pyjson.Number:
		f, err := strconv.ParseFloat(string(t), 64)
		if err == nil {
			return f
		}
	}
	return 0
}

// collectionPublicPayload mirrors collection.py's public payload construction
// (and httpsrv.collectionPublic): manual state overrides the automatic result
// while the automatic block is always exposed.
func collectionPublicPayload(key string, row *collectionRow, rules httpsrv.CollectionRules) *httpsrv.OrderedMap {
	autoState := ""
	autoRule := ""
	autoReason := ""
	autoConfidence := 0.0
	manual := ""
	autoAt := ""
	updatedAt := ""
	if row == nil {
		result := httpsrv.EvaluateCollection(nil, rules)
		autoState = result.String("state")
		autoRule = result.String("rule")
		autoReason = result.String("reason")
		autoConfidence = floatField(result, "confidence")
	} else {
		autoState = row.autoState
		if autoState == "" {
			autoState = httpsrv.UnjudgedState
		}
		autoRule = row.autoRule
		autoReason = row.autoReason
		if row.autoConfidence != nil {
			autoConfidence = *row.autoConfidence
		}
		manual = row.manualState
		autoAt = row.autoAt
		updatedAt = row.updatedAt
	}
	state := autoState
	source := "unjudged"
	rule := autoRule
	reason := autoReason
	var confidence any = autoConfidence
	if autoState != httpsrv.UnjudgedState {
		source = "auto"
	}
	var manualValue any
	if manual != "" {
		state = manual
		source = "manual"
		rule = "manual"
		if manual == httpsrv.CollectionState {
			reason = "人工标记为合集"
		} else {
			reason = "人工标记为非合集"
		}
		confidence = nil
		manualValue = manual
	}
	auto := httpsrv.NewOrderedMap().
		Set("state", autoState).
		Set("rule", autoRule).
		Set("reason", autoReason).
		Set("confidence", autoConfidence).
		Set("updated_at", autoAt)
	return httpsrv.NewOrderedMap().
		Set("key", key).
		Set("state", state).
		Set("source", source).
		Set("manual", manualValue).
		Set("rule", rule).
		Set("reason", reason).
		Set("confidence", confidence).
		Set("auto", auto).
		Set("updated_at", updatedAt)
}

// metadataOf mirrors httpsrv's metadata lookup (progress.metadata).
func metadataOf(item *httpsrv.OrderedMap) *httpsrv.OrderedMap {
	if item == nil {
		return nil
	}
	if progress := item.Map("progress"); progress != nil {
		return progress.Map("metadata")
	}
	return nil
}

// Enrich attaches collection judgments to a page in one pass, lazily writing
// automatic rows for films without one (collection.enrich_items).
func (c *sqliteCollection) Enrich(items []*httpsrv.OrderedMap) error {
	if len(items) == 0 {
		return nil
	}
	ctx, cancel := readCtx()
	defer cancel()
	rules := c.Rules()
	now := c.nowISO()
	for _, item := range items {
		key := httpsrv.CollectionFilmKey(item)
		row, err := c.loadRow(ctx, key)
		if err != nil {
			return err
		}
		if row == nil {
			result := httpsrv.EvaluateCollection(metadataOf(item), rules)
			row, err = c.writeAuto(ctx, key, result, now)
			if err != nil {
				return err
			}
		}
		item.Set("collection", collectionPublicPayload(key, row, rules))
	}
	return nil
}

// EnrichItem is enrich_item (single item).
func (c *sqliteCollection) EnrichItem(item *httpsrv.OrderedMap) error {
	if item == nil {
		return nil
	}
	return c.Enrich([]*httpsrv.OrderedMap{item})
}

// JudgeItem mirrors collection.judge_item: evaluate and persist the automatic
// result without touching the manual state.
func (c *sqliteCollection) JudgeItem(item *httpsrv.OrderedMap) (*httpsrv.OrderedMap, error) {
	ctx, cancel := readCtx()
	defer cancel()
	rules := c.Rules()
	key := httpsrv.CollectionFilmKey(item)
	result := httpsrv.EvaluateCollection(metadataOf(item), rules)
	row, err := c.writeAuto(ctx, key, result, c.nowISO())
	if err != nil {
		return nil, err
	}
	return collectionPublicPayload(key, row, rules), nil
}

// SetManual mirrors collection.set_manual.
func (c *sqliteCollection) SetManual(item *httpsrv.OrderedMap, state *string) (*httpsrv.OrderedMap, error) {
	if state != nil && *state != httpsrv.CollectionState && *state != httpsrv.NotCollectionState {
		return nil, errors.New("合集状态无效")
	}
	ctx, cancel := readCtx()
	defer cancel()
	rules := c.Rules()
	key := httpsrv.CollectionFilmKey(item)
	now := c.nowISO()
	row, err := c.loadRow(ctx, key)
	if err != nil {
		return nil, err
	}
	if row == nil {
		row = &collectionRow{}
	}
	if state == nil {
		// Clearing the manual marker re-evaluates the film; the automatic row
		// is written first (it reloads the row) and the manual fields are then
		// cleared on that same record.
		result := httpsrv.EvaluateCollection(metadataOf(item), rules)
		row, err = c.writeAuto(ctx, key, result, now)
		if err != nil {
			return nil, err
		}
		row.manualState = ""
		row.manualAt = ""
		row.updatedAt = now
		if err := c.saveRow(ctx, key, row); err != nil {
			return nil, err
		}
		return collectionPublicPayload(key, row, rules), nil
	}
	if row.autoState == "" {
		result := httpsrv.EvaluateCollection(metadataOf(item), rules)
		row, err = c.writeAuto(ctx, key, result, now)
		if err != nil {
			return nil, err
		}
	}
	row.manualState = *state
	row.manualAt = now
	row.updatedAt = now
	if err := c.saveRow(ctx, key, row); err != nil {
		return nil, err
	}
	return collectionPublicPayload(key, row, rules), nil
}

// RecomputeAll refreshes automatic results for the given films; manual state
// stays (collection.recompute_all).
func (c *sqliteCollection) RecomputeAll(items []*httpsrv.OrderedMap) (int, error) {
	ctx, cancel := readCtx()
	defer cancel()
	rules := c.Rules()
	now := c.nowISO()
	for _, item := range items {
		key := httpsrv.CollectionFilmKey(item)
		result := httpsrv.EvaluateCollection(metadataOf(item), rules)
		if _, err := c.writeAuto(ctx, key, result, now); err != nil {
			return 0, err
		}
	}
	return len(items), nil
}

// SaveRules validates and stores rules (data/collection-rules.json written
// through A2's single-writer atomic JSON store).
func (c *sqliteCollection) SaveRules(payload *httpsrv.OrderedMap) (httpsrv.CollectionRules, error) {
	base := c.Rules()
	rules, err := httpsrv.ParseCollectionRules(payload, base)
	if err != nil {
		return base, err
	}
	if err := c.app.Data.WriteJSON(fileCollectionRules, rules.Public()); err != nil {
		return base, fmt.Errorf("保存合集规则失败：%w", err)
	}
	c.rulesMu.Lock()
	stored := rules
	c.rulesCache = &stored
	c.rulesMu.Unlock()
	return rules, nil
}

// JudgmentKey mirrors collection._judgment_key: (count, max(updated_at),
// sum(length(manual_state))) used as the response cache key component.
func (c *sqliteCollection) JudgmentKey() (string, bool) {
	ctx, cancel := readCtx()
	defer cancel()
	db := c.store().DB()
	if db == nil {
		return "", false
	}
	var count int
	var maxUpdated string
	var manualLen int
	err := db.QueryRowContext(ctx,
		`SELECT count(*), coalesce(max(updated_at),''), coalesce(sum(length(manual_state)),0) FROM film_collection`).
		Scan(&count, &maxUpdated, &manualLen)
	if err != nil {
		return "", false
	}
	return string(pyjson.Dump([]any{count, maxUpdated, manualLen})), true
}

// ensure sqliteCollection satisfies the httpsrv contract at compile time.
var _ httpsrv.CollectionStore = (*sqliteCollection)(nil)

// ownedIdentifiersFromCatalog builds the "owned" identifier set used by the
// extension API and the discovery inventory: normalized dvdid/number codes of
// catalog films.
func ownedIdentifiersFromCatalog(items []*httpsrv.OrderedMap) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		metadata := metadataOf(item)
		code := ""
		if metadata != nil {
			for _, key := range []string{"dvdid", "number", "code"} {
				if value, ok := metadata.Get(key); ok && httpsrv.Truthy(value) {
					code = strings.TrimSpace(fmt.Sprint(value))
					break
				}
			}
		}
		if code == "" {
			continue
		}
		normalized := strings.ToUpper(strings.ReplaceAll(code, " ", "-"))
		if !seen[normalized] {
			seen[normalized] = true
			out = append(out, normalized)
		}
	}
	return out
}
