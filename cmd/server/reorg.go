package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func loadCategories(db *store.Store) (ruleengine.CategoryConfig, error) {
	cfg := ruleengine.DefaultCategoryConfig()
	row, err := db.Setting("web_settings")
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	var payload struct {
		Categories ruleengine.CategoryConfig `json:"categories"`
	}
	if err := json.Unmarshal([]byte(row.Value), &payload); err != nil {
		return cfg, err
	}
	return payload.Categories.Normalize(), nil
}

func runReorg(ctx context.Context, args []string, db *store.Store, out io.Writer) error {
	dryRun := false
	for _, a := range args {
		if a == "--dry-run" {
			dryRun = true
		} else {
			return errors.New("用法 tg-fnos-dl reorg [--dry-run]")
		}
	}
	cats, err := loadCategories(db)
	if err != nil {
		return err
	}
	res, err := media.Reorg(ctx, db, cats, dryRun, func(line string) {
		fmt.Fprintln(out, line)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "整理完成：重命名 %d 项，刷新 NFO %d 项，跳过 %d 项。\n", res.Renamed, res.Refreshed, res.Skipped)
	return nil
}
