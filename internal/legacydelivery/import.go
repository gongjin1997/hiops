package legacydelivery

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// LogSchema adds a field introduced after the CREATE TABLE in the installation SQL.
const LogSchema = "ALTER TABLE legacy_deploy_service_log ADD COLUMN deploy_level varchar(64);"

type ImportCount struct {
	Table               string
	Inserted, Unchanged int
}

var importTables = []string{"deploy_project", "deploy_progress", "deploy_service_list", "deploy_service_log", "deploy_service_history"}

// ImportDirectory reads one JSON object per source row, from a consistent
// database export. It preserves identifiers, NULL, dates and the original
// serialized property and history text. All selected tables share a transaction.
func ImportDirectory(ctx context.Context, db *sql.DB, dir string, check bool) ([]ImportCount, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	counts, err := ImportDirectoryTx(ctx, tx, dir)
	if err != nil {
		return nil, err
	}
	if !check {
		if err = tx.Commit(); err != nil {
			return nil, err
		}
	}
	return counts, nil
}

// ImportDirectoryTx imports the original delivery tables in the caller's
// selected environment and transaction.
func ImportDirectoryTx(ctx context.Context, tx *sql.Tx, dir string) ([]ImportCount, error) {
	var counts []ImportCount
	for _, table := range importTables {
		f, err := os.Open(filepath.Join(dir, table+".jsonl"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		count, err := importRows(ctx, tx, table, f)
		closeErr := f.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		counts = append(counts, count)
	}
	if len(counts) == 0 {
		return nil, errors.New("目录中没有可导入的交付数据表")
	}
	return counts, nil
}
func importRows(ctx context.Context, tx *sql.Tx, source string, input io.Reader) (ImportCount, error) {
	table := "legacy_" + source
	count := ImportCount{Table: source}
	rows, err := tx.QueryContext(ctx, "SELECT attname FROM pg_attribute WHERE attrelid=$1::regclass AND attnum>0 AND NOT attisdropped", table)
	if err != nil {
		return count, fmt.Errorf("读取目标表 %s: %w", table, err)
	}
	cols := map[string]bool{}
	for rows.Next() {
		var col string
		if err = rows.Scan(&col); err != nil {
			rows.Close()
			return count, err
		}
		cols[col] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return count, err
	}
	candidate := "jsonb_populate_record(NULL::" + table + ",$1::jsonb)"
	add, err := tx.PrepareContext(ctx, "INSERT INTO "+table+" SELECT * FROM "+candidate+" ON CONFLICT(id) DO NOTHING")
	if err != nil {
		return count, err
	}
	defer add.Close()
	compare, err := tx.PrepareContext(ctx, "SELECT to_jsonb(t)=to_jsonb(src) FROM "+table+" t,"+candidate+" src WHERE t.id=src.id FOR SHARE OF t")
	if err != nil {
		return count, err
	}
	defer compare.Close()
	reader := bufio.NewReader(input)
	for line := 1; ; line++ {
		raw, readErr := reader.ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			return count, readErr
		}
		if strings.TrimSpace(raw) != "" {
			var data map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &data); err != nil {
				return count, fmt.Errorf("%s 第 %d 行格式错误", source, line)
			}
			for col := range data {
				if !cols[col] {
					return count, fmt.Errorf("%s 第 %d 行含目标表未定义的列 %q", source, line, col)
				}
			}
			var id string
			if err = json.Unmarshal(data["id"], &id); err != nil || id == "" {
				return count, fmt.Errorf("%s 第 %d 行缺少字符串 id", source, line)
			}
			res, err := add.ExecContext(ctx, raw)
			if err != nil {
				return count, fmt.Errorf("%s 第 %d 行写入失败: %w", source, line, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return count, err
			}
			if n == 1 {
				count.Inserted++
			} else {
				var equal bool
				if err = compare.QueryRowContext(ctx, raw).Scan(&equal); err != nil {
					return count, err
				}
				if !equal {
					return count, fmt.Errorf("%s 第 %d 行主键已存在且内容不同", source, line)
				}
				count.Unchanged++
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	return count, nil
}
