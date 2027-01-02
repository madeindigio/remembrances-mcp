package migrations

import (
	"context"
	"fmt"
	"log/slog"
)

// Pooling is how the vectors of a store were pooled by a GGUF model: of the
// text (memories, events, knowledge base) and of the code. "" when it is not
// known, or when another provider made them.
//
// Vectors pooled in different ways cannot be compared, and nothing in a vector
// tells them apart, so the store records it. A store without a record that has
// vectors was written before 3.2, which always used the mean.
type Pooling struct{ Text, Code string }

// PoolingState is the record of the store.
type PoolingState struct {
	Pooling
	// Recorded is false when the store has no record.
	Recorded bool
	// RebuildText and RebuildCode are true from the moment reembed starts to
	// replace those vectors by others with the pooling Target, until all are
	// replaced. Cleared is true once none of the old ones is left.
	RebuildText, RebuildCode, Cleared bool
	Target                            Pooling
}

// Rebuilding tells whether reembed started to change the pooling and did not
// finish.
func (s PoolingState) Rebuilding() bool { return s.RebuildText || s.RebuildCode }

// poolingTable holds the one record, embedding_pooling:current. It is defined
// when it is first written and has no tenant data.
const poolingTable = "embedding_pooling"

// ReadPooling reads the record of the store. It only reads.
func ReadPooling(ctx context.Context, exec Executor) (PoolingState, error) {
	var s PoolingState
	rows, err := exec.Query(ctx, "SELECT * FROM "+poolingTable+":current;", nil)
	if err != nil {
		if isMissingTableError(err) {
			return s, nil
		}
		return s, fmt.Errorf("read the embedding pooling: %w", err)
	}
	if len(rows) == 0 {
		return s, nil
	}
	r := rows[0]
	s.Recorded = true
	s.Text, s.Code = stringOf(r["text"]), stringOf(r["code"])
	s.Target = Pooling{Text: stringOf(r["target_text"]), Code: stringOf(r["target_code"])}
	s.RebuildText, _ = r["rebuild_text"].(bool)
	s.RebuildCode, _ = r["rebuild_code"].(bool)
	s.Cleared, _ = r["cleared"].(bool)
	return s, nil
}

// WritePooling replaces the record of the store.
func WritePooling(ctx context.Context, exec Executor, s PoolingState) error {
	if _, err := exec.Query(ctx, "DEFINE TABLE IF NOT EXISTS "+poolingTable+" SCHEMALESS;", nil); err != nil {
		return fmt.Errorf("define %s: %w", poolingTable, err)
	}
	if _, err := exec.Query(ctx, "UPSERT "+poolingTable+":current SET text = $text, code = $code, target_text = $target_text, target_code = $target_code, rebuild_text = $rebuild_text, rebuild_code = $rebuild_code, cleared = $cleared;",
		map[string]interface{}{"text": s.Text, "code": s.Code, "target_text": s.Target.Text, "target_code": s.Target.Code,
			"rebuild_text": s.RebuildText, "rebuild_code": s.RebuildCode, "cleared": s.Cleared}); err != nil {
		return fmt.Errorf("record the embedding pooling: %w", err)
	}
	return nil
}

// HasVectors tells whether the store holds vectors of the text and of the
// code. It only reads.
func HasVectors(ctx context.Context, exec Executor) (text, code bool, err error) {
	for _, vi := range VectorIndexes {
		src := reembedSources[vi.Table]
		if src.mode == ReembedModeDerived || (src.mode == ReembedModeClear && code) || (src.mode == ReembedModeEmbed && text) {
			continue
		}
		rows, err := exec.Query(ctx, fmt.Sprintf("SELECT id FROM %s WHERE %s != NONE LIMIT 1;", vi.Table, vi.Field), nil)
		if err != nil {
			if isMissingTableError(err) {
				continue
			}
			return text, code, fmt.Errorf("look for vectors in %s: %w", vi.Table, err)
		}
		if len(rows) > 0 {
			text = text || src.mode == ReembedModeEmbed
			code = code || src.mode == ReembedModeClear
		}
	}
	return text, code, nil
}

// ClearForPooling removes the vectors of the text, of the code or of both, so
// that Reembed makes them again with the pooling target. It records first that
// it starts, and then that none is left: run again after an interruption with
// the same target, it does nothing once they are gone, and the rows that
// Reembed already did are kept.
func ClearForPooling(ctx context.Context, exec Executor, dim int, target Pooling, text, code bool) error {
	s, err := ReadPooling(ctx, exec)
	if err != nil {
		return err
	}
	// What an earlier run left half done is always part of this one.
	text, code = text || s.RebuildText, code || s.RebuildCode
	same := s.RebuildText == text && s.RebuildCode == code &&
		(!text || s.Target.Text == target.Text) && (!code || s.Target.Code == target.Code)
	if s.Cleared && same {
		return nil
	}
	s.RebuildText, s.RebuildCode, s.Cleared, s.Target = text, code, false, target
	if err := WritePooling(ctx, exec, s); err != nil {
		return err
	}
	level := CompatibilityLevel(ctx, exec)
	run := func(table, query string) error {
		if _, err := exec.Query(ctx, query, nil); err != nil && !isMissingTableError(err) {
			return fmt.Errorf("clear the vectors of %s: %w", table, err)
		}
		return nil
	}
	cols, err := StoredVectorColumns(ctx, exec)
	if err != nil {
		return err
	}
	for _, c := range cols {
		vi, mode := vectorIndexFor(c.Table), reembedSources[c.Table].mode
		if !c.Defined() || (mode == ReembedModeClear && !code) || (mode != ReembedModeClear && !text) {
			continue
		}
		if mode == ReembedModeDerived {
			if err := run(c.Table, "DELETE "+c.Table+" RETURN NONE;"); err != nil {
				return err
			}
			continue
		}
		if mode == ReembedModeEmbed {
			// The index refuses a row without a vector of its width, and the
			// field a row without one. Reembed puts both back.
			if err := run(c.Table, fmt.Sprintf("REMOVE INDEX IF EXISTS %s ON TABLE %s;", vi.Index, vi.Table)); err != nil {
				return err
			}
			if err := run(c.Table, reembedFieldStatement(ctx, exec, level, vi.Table, vi.Field, dim, true, "relax")); err != nil {
				return err
			}
		}
		if c.Table == "events" {
			if err := run(c.Table, "UPDATE events SET "+EventPieceField+" = NONE WHERE "+EventPieceField+" != NONE RETURN NONE;"); err != nil {
				return err
			}
		}
		if err := run(c.Table, fmt.Sprintf("UPDATE %s SET %s = NONE WHERE %s != NONE RETURN NONE;", c.Table, vi.Field, vi.Field)); err != nil {
			return err
		}
		slog.Info("reembed: vectors with another pooling cleared", "table", c.Table)
	}
	if code {
		if err := run("code_files", "UPDATE code_files SET file_hash = '' WHERE file_hash != '' RETURN NONE;"); err != nil {
			return err
		}
	}
	s.Cleared = true
	return WritePooling(ctx, exec, s)
}
