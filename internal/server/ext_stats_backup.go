package server

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/notify"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// registerWave2A2 挂载 Wave 2A-2 的十个独立路由。
func (s *Server) registerWave2A2(private, queue *http.ServeMux) {
	private.HandleFunc("POST /api/task-imports", s.createTaskImport)
	private.HandleFunc("POST /api/task-imports/{id}/commit", s.commitTaskImport)
	private.HandleFunc("GET /api/task-exports", s.exportTasks)
	private.HandleFunc("GET /api/config-backup", s.getConfigBackup)
	private.HandleFunc("POST /api/config-restores", s.createConfigRestore)
	private.HandleFunc("POST /api/config-restores/{id}/commit", s.commitConfigRestore)
	private.HandleFunc("GET /api/stats", s.getStats)
	private.HandleFunc("GET /api/reports/schedule", s.getReportSchedule)
	private.HandleFunc("PUT /api/reports/schedule", s.putReportSchedule)
	private.HandleFunc("POST /api/reports/preview", s.previewReport)
	private.HandleFunc("POST /api/reports/send-now", s.sendReportNow)
	_ = queue
}

type taskImportInput struct {
	Format  string `json:"format"`
	Content string `json:"content"`
}

type taskImportItem struct {
	ID       string `json:"id"`
	URL      string `json:"url,omitempty"`
	Status   string `json:"status"`
	Line     int    `json:"line"`
	Link     string `json:"link,omitempty"`
	Error    string `json:"error,omitempty"`
	Result   string `json:"result"`
	Reason   string `json:"reason,omitempty"`
	Priority int64  `json:"priority,omitempty"`
	Category string `json:"category,omitempty"`
	TaskID   int64  `json:"task_id,omitempty"`
}

func (s *Server) createTaskImport(w http.ResponseWriter, r *http.Request) {
	content, format, err := readImportPayload(r)
	if err != nil {
		fail(w, 400, err)
		return
	}
	content = strings.TrimPrefix(content, "\xef\xbb\xbf")
	items, invalids := parseImportContent(format, content)
	if len(items)+len(invalids) > 5000 {
		fail(w, 400, errors.New("一次最多导入 5000 条"))
		return
	}
	s.mu.RLock()
	account := accountFromSessions(s.sessions)
	s.mu.RUnlock()
	if account == 0 {
		fail(w, 409, engine.ErrOffline)
		return
	}
	seen := map[string]bool{}
	payload := M{"items": []taskImportItem{}}
	all := append(items, invalids...)
	for idx, item := range all {
		key := item.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		_ = idx
		payload["items"] = append(payload["items"].([]taskImportItem), item)
	}
	allItems := payload["items"].([]taskImportItem)
	for i := range allItems {
		allItems[i] = normalizeImportItem(allItems[i])
		allItems[i].Line = i + 1
	}
	s.markImportDuplicates(account, allItems)
	for i := range allItems {
		allItems[i].Result = allItems[i].Status
		allItems[i].Reason = allItems[i].Error
		if allItems[i].URL == "" {
			allItems[i].URL = allItems[i].Link
		}
	}
	plan := store.Plan{AccountID: account, Kind: "task_import", PayloadJSON: mustJSON(payload), RequestHash: sha256Hex(content)}
	items0 := make([]store.PlanItem, 0, len(payload["items"].([]taskImportItem)))
	for _, item := range payload["items"].([]taskImportItem) {
		items0 = append(items0, store.PlanItem{PlanID: plan.ID, ItemKey: item.ID, Decision: item.Status, PayloadJSON: mustJSON(item), Selected: item.Status == "valid"})
	}
	if err := s.db.CreatePlan(r.Context(), &plan, items0); err != nil {
		fail(w, 500, err)
		return
	}
	valid, duplicate, invalid := 0, 0, 0
	for _, item := range payload["items"].([]taskImportItem) {
		switch item.Status {
		case "valid":
			valid++
		case "duplicate":
			duplicate++
		default:
			invalid++
		}
	}
	respond(w, M{"plan_id": plan.ID, "revision": plan.Revision, "total": len(payload["items"].([]taskImportItem)), "valid": valid, "duplicate": duplicate, "invalid": invalid, "items": payload["items"].([]taskImportItem)}, nil)
}

func readImportPayload(r *http.Request) (string, string, error) {
	if ct := r.Header.Get("Content-Type"); strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(5 << 20); err != nil {
			return "", "", errors.New("文件不能超过 5 MiB")
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			return "", "", errors.New("缺少上传文件")
		}
		defer file.Close()
		raw, err := io.ReadAll(file)
		if err != nil || len(raw) > 5<<20 {
			return "", "", errors.New("读取文件失败或超过 5 MiB")
		}
		return string(raw), "auto", nil
	}
	var input taskImportInput
	if err := decode(r, &input); err != nil {
		return "", "", err
	}
	if len(input.Content) > 5<<20 {
		return "", "", errors.New("内容不能超过 5 MiB")
	}
	return input.Content, input.Format, nil
}

func parseImportContent(format, content string) (valid, invalid []taskImportItem) {
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" || format == "auto" {
		trimmed := strings.TrimSpace(strings.TrimPrefix(content, "\xef\xbb\xbf"))
		switch {
		case strings.HasPrefix(trimmed, "{"):
			format = "json"
		case strings.Contains(trimmed, ","):
			format = "csv"
		default:
			format = "txt"
		}
	}
	switch format {
	case "txt":
		for i, line := range strings.Split(content, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if rejectImportValue(line) {
				invalid = append(invalid, importInvalid(fmt.Sprintf("line-%d", i+1), "禁止本地路径或带凭据 URL"))
				continue
			}
			if _, err := parseOneTelegramLink(line); err != nil {
				invalid = append(invalid, importInvalid(fmt.Sprintf("line-%d", i+1), err.Error()))
				continue
			}
			item := taskImportItem{ID: "msg-" + sha256Hex(line), URL: line, Status: "valid", Line: len(valid) + 1, Link: line, Result: "valid"}
			valid = append(valid, item)
		}
	case "csv":
		reader := csv.NewReader(strings.NewReader(content))
		rows, err := reader.ReadAll()
		if err != nil {
			invalid = append(invalid, importInvalid("csv", "CSV 格式无效"))
			return
		}
		for i, row := range rows {
			if i == 0 && (strings.EqualFold(strings.TrimSpace(row[0]), "url") || strings.EqualFold(strings.TrimSpace(row[0]), "link")) {
				continue
			}
			if len(row) == 0 || strings.TrimSpace(row[0]) == "" {
				continue
			}
			line := strings.TrimSpace(row[0])
			if rejectImportValue(line) {
				invalid = append(invalid, importInvalid(fmt.Sprintf("csv-%d", i+1), "禁止本地路径或带凭据 URL"))
				continue
			}
			if _, err := parseOneTelegramLink(line); err != nil {
				invalid = append(invalid, importInvalid(fmt.Sprintf("csv-%d", i+1), err.Error()))
				continue
			}
			item := taskImportItem{ID: "msg-" + sha256Hex(line), URL: line, Status: "valid", Line: len(valid) + 1, Link: line, Result: "valid"}
			if len(row) > 1 {
				if p, err := strconv.ParseInt(strings.TrimSpace(row[1]), 10, 64); err == nil && p > 0 && p <= 100 {
					item.Priority = p
				}
			}
			if len(row) > 2 {
				item.Category = strings.TrimSpace(row[2])
			}
			valid = append(valid, item)
		}
	case "json":
		var payload struct {
			SchemaVersion int                  `json:"schema_version"`
			Items         []taskImportItemJSON `json:"items"`
		}
		if err := json.Unmarshal([]byte(content), &payload); err != nil {
			invalid = append(invalid, importInvalid("json", "JSON 格式无效"))
			return
		}
		if payload.SchemaVersion != 1 && payload.SchemaVersion != 0 {
			invalid = append(invalid, importInvalid("json", "不支持的 schema_version"))
			return
		}
		for i, raw := range payload.Items {
			line := strings.TrimSpace(raw.Link)
			if raw.MsgID <= 0 || rejectImportValue(line) {
				invalid = append(invalid, importInvalid(raw.ID, fmt.Sprintf("第 %d 条无效", i+1)))
				continue
			}
			valid = append(valid, taskImportItem{ID: raw.ID, URL: line, Status: "valid", Line: i + 1, Link: line, Result: "valid", Priority: raw.Priority, Category: raw.Category})
		}
	default:
		invalid = append(invalid, importInvalid("format", "仅支持 txt、csv 或 json"))
	}
	return
}

type taskImportItemJSON struct {
	ID       string `json:"id"`
	Link     string `json:"link"`
	MsgID    int64  `json:"msg_id"`
	Priority int64  `json:"priority"`
	Category string `json:"category"`
}

func rejectImportValue(raw string) bool {
	value := strings.TrimSpace(raw)
	if value == "" || filepath.IsAbs(value) || strings.Contains(value, `\`) {
		return true
	}
	if u, err := url.Parse(value); err == nil {
		if u.User != nil || (u.Host != "" && u.Scheme != "https") {
			return true
		}
		if strings.Contains(value, "?") && strings.Contains(strings.ToLower(u.RawQuery), "token=") {
			return true
		}
	}
	return false
}

func importInvalid(id, reason string) taskImportItem {
	if id == "" {
		id = "invalid-" + sha256Hex(reason)
	}
	return taskImportItem{ID: id, Status: "invalid", Result: "invalid", Error: reason, Reason: reason}
}

func (s *Server) commitTaskImport(w http.ResponseWriter, r *http.Request) {
	var input struct {
		RequestID string `json:"request_id"`
		Revision  int64  `json:"revision"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	planID := r.PathValue("id")
	var err error
	var plan store.Plan
	plan, err = s.db.GetPlan(planID)
	if plan.ID == "" {
		fail(w, 404, errors.New("计划不存在"))
		return
	}
	if err != nil {
		fail(w, 404, errors.New("计划不存在"))
		return
	}
	items, _ := s.db.ListPlanItems(planID)
	if err != nil {
		fail(w, 500, err)
		return
	}
	s.mu.RLock()
	ss := s.sessions
	s.mu.RUnlock()
	if ss == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	preWindow := make(map[string]store.Task)
	preDialogs := make(map[string]store.Dialog)
	refreshedDialogs := false
	if ss != nil {
		for _, planItem := range items {
			if planItem.Selected == false || planItem.Decision != "valid" {
				continue
			}
			var view taskImportItem
			if json.Unmarshal([]byte(planItem.PayloadJSON), &view) != nil {
				continue
			}
			link, err := parseOneTelegramLink(view.Link)
			if err != nil {
				continue
			}
			dlg, err := s.resolveDialogForLink(r.Context(), ss, link, &refreshedDialogs)
			if err != nil {
				continue
			}
			preDialogs[view.ID] = dlg
			tempSource := store.Source{AccountID: ss.UserID(), PeerKey: dlg.PeerKey, PeerType: dlg.PeerType, RawPeerID: dlg.RawPeerID, TDLChatArg: dlg.TDLChatArg, Title: dlg.Title, Username: dlg.Username}
			msgs, err := poller.Window(r.Context(), ss, engine.Interactive, tempSource, link.MsgID, link.MsgID)
			if err != nil {
				continue
			}
			var message *engine.Message
			for index := range msgs {
				if msgs[index].MsgID == link.MsgID {
					message = &msgs[index]
					break
				}
			}
			if message == nil {
				continue
			}
			result := ruleengine.EvaluateGroup([]ruleengine.RawMessage{message.RawMessage}, ruleengine.DefaultRule())
			if len(result) == 0 || result[0].SkipReason != "" {
				continue
			}
			preWindow[view.ID] = poller.TaskFromResult(tempSource, result[0], message.JSON)
		}
	}
	resp, err := s.db.CommitPlanIdempotent(r.Context(), store.PlanCommitRequest{
		AccountID: ss.UserID(), Kind: "task_import", RequestID: input.RequestID, RequestHash: hashRequestOrPanic(input), PlanID: planID, Revision: input.Revision,
	}, func(tx *store.Tx) (any, error) {
		out := M{"added": int64(0), "duplicate": int64(0), "failed": int64(0), "items": []taskImportItem{}}
		for _, pitem := range items {
			if !pitem.Selected {
				continue
			}
			var item taskImportItem
			if err := json.Unmarshal([]byte(pitem.PayloadJSON), &item); err != nil {
				out["items"] = append(out["items"].([]taskImportItem), taskImportItem{ID: pitem.ItemKey, URL: item.URL, Status: "failed", Line: item.Line, Error: "预览数据无效", Result: "failed", Reason: "预览数据无效"})
				out["failed"] = out["failed"].(int64) + 1
				continue
			}
			link, err := parseOneTelegramLink(item.Link)
			if err != nil {
				out["items"] = append(out["items"].([]taskImportItem), taskImportItem{ID: item.ID, URL: item.URL, Status: "failed", Line: item.Line, Error: err.Error(), Result: "failed", Reason: err.Error()})
				out["failed"] = out["failed"].(int64) + 1
				continue
			}
			var dialog *store.Dialog
			if preDlg, ok := preDialogs[item.ID]; ok {
				dialog = &preDlg
			} else {
				dialog = resolveDialogForLink(link, tx)
			}
			if dialog == nil {
				out["items"] = append(out["items"].([]taskImportItem), taskImportItem{ID: item.ID, URL: item.URL, Status: "failed", Line: item.Line, Error: "来源未知或会话不可用", Result: "failed", Reason: "来源未知或会话不可用"})
				out["failed"] = out["failed"].(int64) + 1
				continue
			}
			source, err := tx.EnsureQuickSource(store.Source{AccountID: ss.UserID(), PeerKey: dialog.PeerKey, PeerType: dialog.PeerType, RawPeerID: dialog.RawPeerID, TDLChatArg: dialog.TDLChatArg, Title: dialog.Title, Username: dialog.Username, PollIntervalSec: 300, FilterRulesJSON: "{}"})
			if err != nil {
				return nil, err
			}
			task := store.Task{AccountID: ss.UserID(), SourceID: source.ID, PeerKey: source.PeerKey, MsgID: link.MsgID, Priority: maxInt64(item.Priority, 1), ResolvedTargetDir: s.settings.DefaultTarget, Status: "pending"}
			if enriched, ok := preWindow[item.ID]; ok {
				task = enriched
				task.SourceID = source.ID
				task.PeerKey = source.PeerKey
				task.AccountID = ss.UserID()
				task.ResolvedTargetDir = s.settings.DefaultTarget
			}
			id, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: task})
			if errors.Is(err, store.ErrDuplicate) {
				out["duplicate"] = out["duplicate"].(int64) + 1
				out["items"] = append(out["items"].([]taskImportItem), taskImportItem{ID: item.ID, URL: item.URL, Status: "duplicate", Line: item.Line, Result: "duplicate"})
				continue
			}
			if err != nil {
				out["failed"] = out["failed"].(int64) + 1
				out["items"] = append(out["items"].([]taskImportItem), taskImportItem{ID: item.ID, URL: item.URL, Status: "failed", Line: item.Line, Error: err.Error(), Result: "failed", Reason: err.Error()})
				continue
			}
			out["added"] = out["added"].(int64) + 1
			out["items"] = append(out["items"].([]taskImportItem), taskImportItem{ID: item.ID, URL: item.URL, Status: "added", Line: item.Line, Result: "added", TaskID: id})
		}
		return out, nil
	})
	switch {
	case errors.Is(err, store.ErrPlanExpired):
		fail(w, 410, err)
		return
	case errors.Is(err, store.ErrPlanConflict), errors.Is(err, store.ErrPlanRevision):
		fail(w, 409, err)
		return
	case err != nil:
		fail(w, 400, err)
		return
	}
	respondRaw(w, resp)
}

func resolveDialogForLink(link ParsedLink, tx *store.Tx) *store.Dialog {
	dialogs, err := tx.Dialogs()
	if err != nil {
		return nil
	}
	for index := range dialogs {
		if (link.ChannelID > 0 && dialogs[index].RawPeerID == link.ChannelID) ||
			(link.Username != "" && strings.EqualFold(dialogs[index].Username, link.Username)) {
			return &dialogs[index]
		}
	}
	sources, err := tx.AllSources()
	if err != nil {
		return nil
	}
	for index := range sources {
		if (link.ChannelID > 0 && sources[index].RawPeerID == link.ChannelID) ||
			(link.Username != "" && strings.EqualFold(sources[index].Username, link.Username)) {
			return &store.Dialog{PeerKey: sources[index].PeerKey, PeerType: sources[index].PeerType, RawPeerID: sources[index].RawPeerID, TDLChatArg: sources[index].TDLChatArg, Title: sources[index].Title, Username: sources[index].Username}
		}
	}
	return nil
}

func (s *Server) exportTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	format := strings.ToLower(firstStr(q.Get("format"), "txt"))
	scope := firstStr(q.Get("scope"), "history")
	sourceID, _ := strconv.ParseInt(q.Get("source_id"), 10, 64)
	tasks, err := s.db.ListTasksForExport(r.Context(), store.TaskExportFilter{Scope: scope, SourceID: sourceID, Query: q.Get("q")})
	if err != nil {
		fail(w, 500, err)
		return
	}
	rows := make([]exportRow, 0, len(tasks))
	for _, t := range tasks {
		rows = append(rows, exportTaskRow(t))
	}
	writeExport(w, format, rows)
}

type exportRow struct {
	Link    string
	Name    string
	Status  string
	Size    int64
	MsgID   int64
	Created int64
}

func exportTaskRow(t store.TaskExportItem) exportRow {
	link := ""
	if t.SourceUsername != "" {
		link = fmt.Sprintf("https://t.me/%s/%d", strings.TrimPrefix(t.SourceUsername, "@"), t.MsgID)
	} else if t.SourceRawPeerID > 0 {
		link = fmt.Sprintf("https://t.me/c/%d/%d", t.SourceRawPeerID, t.MsgID)
	} else if t.PeerKey != "" && strings.HasPrefix(t.PeerKey, "@") {
		link = fmt.Sprintf("https://t.me/%s/%d", strings.TrimPrefix(t.PeerKey, "@"), t.MsgID)
	}
	return exportRow{Link: link, Name: t.FileName, Status: t.Status, Size: t.FileSize, MsgID: t.MsgID, Created: t.CreatedAt}
}

func writeExport(w http.ResponseWriter, format string, rows []exportRow) {
	stamp := time.Now().Format("20060102-150405")
	switch format {
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"tasks-%s.csv\"", stamp))
		wr := csv.NewWriter(w)
		_ = wr.Write([]string{"url", "file_name", "status", "size", "msg_id", "created_at"})
		for _, row := range rows {
			_ = wr.Write([]string{csvSafe(row.Link), csvSafe(row.Name), row.Status, strconv.FormatInt(row.Size, 10), strconv.FormatInt(row.MsgID, 10), strconv.FormatInt(row.Created, 10)})
		}
		wr.Flush()
	case "json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"tasks-%s.json\"", stamp))
		_ = json.NewEncoder(w).Encode(M{"schema_version": 1, "items": rows})
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"tasks-%s.txt\"", stamp))
		for _, row := range rows {
			if row.Link != "" {
				fmt.Fprintln(w, row.Link)
			}
		}
	}
}

func csvSafe(value string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	if strings.HasPrefix(value, "=") || strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-") || strings.HasPrefix(value, "@") ||
		strings.HasPrefix(value, "\t") || strings.HasPrefix(value, "\r") || strings.HasPrefix(value, "\n") ||
		strings.HasPrefix(trimmed, "=") || strings.HasPrefix(trimmed, "+") || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "@") {
		return "'" + value
	}
	return value
}

func (s *Server) getConfigBackup(w http.ResponseWriter, r *http.Request) {
	backup, err := s.buildConfigBackup(r.Context())
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, backup, nil)
}

func (s *Server) buildConfigBackup(ctx context.Context) (M, error) {
	settings := s.settings
	settings.FrameAncestors = []string{}
	sources, err := s.db.AllSources()
	if err != nil {
		return nil, err
	}
	aliases := make([]M, 0, len(sources))
	for _, src := range sources {
		if src.Deleted {
			continue
		}
		aliases = append(aliases, M{
			"peer_key": src.PeerKey, "peer_type": src.PeerType, "raw_peer_id": src.RawPeerID,
			"tdl_chat_arg": src.TDLChatArg, "title": src.Title, "username": src.Username,
			"enabled": src.Enabled, "auto_watch": src.AutoWatch, "poll_interval_sec": src.PollIntervalSec,
			"target_dir": src.TargetDir, "media_mode": src.MediaMode, "naming_template": src.NamingTemplate,
			"filter_rules_json": src.FilterRulesJSON, "routing_rules_json": src.RoutingRulesJSON,
			"scope_json": src.ScopeJSON, "ad_policy_json": src.AdPolicyJSON,
		})
	}
	rawTemplates, _ := s.db.AppSetting("rule_templates")
	rawSchedule, _ := s.db.AppSetting("schedule_v1")
	rawQuota, _ := s.db.AppSetting("quota_v1")
	rawAdaptive, _ := s.db.AppSetting("adaptive_concurrency_v1")
	templates := parseJSONValue(rawTemplates)
	schedule := parseJSONValue(rawSchedule)
	quota := parseJSONValue(rawQuota)
	adaptive := parseJSONValue(rawAdaptive)
	backup := M{"schema_version": 1, "app_version": Version, "exported_at": time.Now().Unix(), "source_aliases": aliases, "settings": settings, "templates": templates, "schedule": schedule, "quota": quota, "adaptive_concurrency": adaptive}
	backup["checksum"] = sha256Hex(mustJSON(backup))
	return backup, nil
}

func parseJSONValue(raw string) any {
	if raw == "" {
		return []any{}
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return []any{}
	}
	return value
}

func (s *Server) createConfigRestore(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Backup       M                 `json:"backup"`
		PathMappings map[string]string `json:"path_mappings"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	validation := s.validateConfigRestore(input.Backup, input.PathMappings)
	payload := M{"backup": input.Backup, "path_mappings": input.PathMappings, "validation": validation}
	plan := store.Plan{AccountID: s.extAccountID(), Kind: "config_restore", PayloadJSON: mustJSON(payload), RequestHash: sha256Hex(mustJSON(payload))}
	if err := s.db.CreatePlan(r.Context(), &plan, []store.PlanItem{{PlanID: plan.ID, ItemKey: "restore", Decision: "preview", PayloadJSON: "{}"}}); err != nil {
		fail(w, 500, err)
		return
	}
	validation["plan_id"] = plan.ID
	validation["revision"] = plan.Revision
	respond(w, validation, nil)
}

var errRestoreValidation = errors.New("备份无效或目标路径仍不在允许目录内")

func (s *Server) validateConfigRestore(backup M, mappings map[string]string) M {
	valid := false
	unmappedSet := map[string]bool{}
	warnings := []string{}
	matched := []any{}
	if backup != nil {
		if version, ok := backup["schema_version"].(float64); ok && version == 1 {
			if checksum, _ := backup["checksum"].(string); checksum != "" {
				test := make(M, len(backup))
				for key, value := range backup {
					test[key] = value
				}
				delete(test, "checksum")
				valid = sha256Hex(mustJSON(test)) == checksum
				if !valid {
					warnings = append(warnings, "备份校验值不匹配")
				}
			} else {
				warnings = append(warnings, "备份缺少校验值")
			}
		} else {
			warnings = append(warnings, "仅支持 schema_version 1")
		}
		aliasRows, _ := s.db.AllSources()
		dialogs, _ := s.db.Dialogs()
		knownPeers := map[string]bool{}
		for _, source := range aliasRows {
			knownPeers[source.PeerKey] = true
		}
		for _, dialog := range dialogs {
			knownPeers[dialog.PeerKey] = true
		}
		if aliases, ok := backup["source_aliases"].([]any); ok {
			for _, raw := range aliases {
				alias, _ := raw.(map[string]any)
				peerKey, _ := alias["peer_key"].(string)
				if knownPeers[peerKey] {
					matched = append(matched, alias)
				}
				if target, _ := alias["target_dir"].(string); target != "" {
					mapped := mapRestorePath(target, mappings)
					if _, err := config.ValidateAllowedPath(mapped, s.cfg.AllowedRoots); err != nil {
						unmappedSet[target] = true
					}
				}
			}
		}
		if settings, ok := backup["settings"].(map[string]any); ok {
			if target, _ := settings["default_target"].(string); target != "" {
				mapped := mapRestorePath(target, mappings)
				if _, err := config.ValidateAllowedPath(mapped, s.cfg.AllowedRoots); err != nil {
					unmappedSet[target] = true
				}
			}
		}
	}
	unmapped := make([]string, 0, len(unmappedSet))
	for p := range unmappedSet {
		unmapped = append(unmapped, p)
	}
	sort.Strings(unmapped)
	requires := []string{"Telegram 会话登录", "Google Drive / OneDrive / S3 / WebDAV 网盘授权", "Telegram Bot Token / 通知 Webhook 密钥"}
	return M{"valid": valid, "unmapped_paths": unmapped, "matched_sources": matched, "warnings": warnings, "requires_reauth": requires}
}

func mapRestorePath(path string, mappings map[string]string) string {
	if path == "" || len(mappings) == 0 {
		return path
	}
	normalized := filepath.ToSlash(path)
	keys := make([]string, 0, len(mappings))
	for k := range mappings {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, old := range keys {
		newRoot := strings.TrimSpace(mappings[old])
		if newRoot == "" {
			continue
		}
		oldNorm := strings.TrimRight(filepath.ToSlash(old), "/")
		if oldNorm == "" {
			continue
		}
		if normalized == oldNorm || strings.HasPrefix(normalized, oldNorm+"/") {
			suffix := strings.TrimPrefix(normalized, oldNorm)
			combined := strings.TrimRight(filepath.ToSlash(newRoot), "/") + suffix
			return filepath.FromSlash(combined)
		}
	}
	return path
}

func mergeRestoreMappings(planRaw any, override map[string]string) map[string]string {
	out := map[string]string{}
	if m, ok := planRaw.(map[string]any); ok {
		for k, v := range m {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				out[k] = s
			}
		}
	}
	for k, v := range override {
		if strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	return out
}

func remapBackupSettings(raw any, mappings map[string]string, allowedRoots []string) any {
	if raw == nil {
		return nil
	}
	var m map[string]any
	b, err := json.Marshal(raw)
	if err != nil || json.Unmarshal(b, &m) != nil {
		return raw
	}
	if target, _ := m["default_target"].(string); target != "" {
		mapped := mapRestorePath(target, mappings)
		if canonical, err := config.ValidateAllowedPath(mapped, allowedRoots); err == nil {
			m["default_target"] = canonical
		} else {
			m["default_target"] = mapped
		}
	}
	if routing, ok := m["routing"].(map[string]any); ok {
		if rules, ok := routing["rules"].([]any); ok {
			for _, item := range rules {
				ruleMap, _ := item.(map[string]any)
				targetMap, _ := ruleMap["target"].(map[string]any)
				if td, _ := targetMap["target_dir"].(string); td != "" {
					mapped := mapRestorePath(td, mappings)
					if canonical, err := config.ValidateAllowedPath(mapped, allowedRoots); err == nil {
						targetMap["target_dir"] = canonical
					} else {
						targetMap["target_dir"] = mapped
					}
				}
			}
		}
	}
	return m
}

func (s *Server) commitConfigRestore(w http.ResponseWriter, r *http.Request) {
	var input struct {
		RequestID    string            `json:"request_id"`
		Revision     int64             `json:"revision"`
		PathMappings map[string]string `json:"path_mappings"`
		MergeMode    string            `json:"merge_mode"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	planID := r.PathValue("id")
	var err error
	var plan store.Plan
	plan, err = s.db.GetPlan(planID)
	if err != nil || plan.ID == "" {
		fail(w, 404, errors.New("计划不存在"))
		return
	}
	payload := M{}
	if err = json.Unmarshal([]byte(plan.PayloadJSON), &payload); err != nil {
		fail(w, 500, err)
		return
	}
	backupMap, _ := payload["backup"].(M)
	effectiveMappings := mergeRestoreMappings(payload["path_mappings"], input.PathMappings)
	validation := s.validateConfigRestore(backupMap, effectiveMappings)
	currentSettings, _ := s.db.AppSetting("web_settings")
	var restoreReceipt json.RawMessage
	restoreReceipt, err = s.db.CommitPlanIdempotent(r.Context(), store.PlanCommitRequest{
		AccountID: s.extAccountID(), Kind: "config_restore", RequestID: input.RequestID, RequestHash: hashRequestOrPanic(input), PlanID: planID, Revision: input.Revision,
	}, func(tx *store.Tx) (any, error) {
		if validation["valid"] != true || len(validation["unmapped_paths"].([]string)) > 0 {
			return nil, errRestoreValidation
		}
		if err := tx.SaveSetting(store.Setting{Key: "qccsao_tjjbqh_snapshot_v1", Value: currentSettings}); err != nil {
			return nil, err
		}
		settings := remapBackupSettings(backupMap["settings"], effectiveMappings, s.cfg.AllowedRoots)
		if (input.MergeMode == "merge" && currentSettings != "") || settings == nil {
			settings = s.settings
		}
		if err := saveSettingsJSON(tx, "web_settings", settings); err != nil {
			return nil, err
		}
		if err := tx.SaveSetting(store.Setting{Key: "repair_policy_v1", Value: `{"mode":"notify_only","daily_limit":5}`}); err != nil {
			return nil, err
		}
		aliases, _ := backupMap["source_aliases"].([]any)
		sources, _ := tx.AllSources()
		current := make(map[string]store.Source, len(sources))
		for _, source := range sources {
			current[source.PeerKey] = source
		}
		created, updated := int64(0), int64(0)
		for _, raw := range aliases {
			alias, _ := raw.(map[string]any)
			peerKey, _ := alias["peer_key"].(string)
			if peerKey == "" || !validationMatched(validation, peerKey) {
				continue
			}
			source := restoreSource(alias, s.extAccountID())
			if source.TargetDir != "" {
				mapped := mapRestorePath(source.TargetDir, effectiveMappings)
				if canonical, err := config.ValidateAllowedPath(mapped, s.cfg.AllowedRoots); err == nil {
					source.TargetDir = canonical
				} else {
					source.TargetDir = mapped
				}
			}
			if existing, ok := current[peerKey]; ok {
				source.ID = existing.ID
				source.WatermarkInitialized = existing.WatermarkInitialized
				source.LastSeenMsgID = existing.LastSeenMsgID
				source.AccountID = existing.AccountID
				if err := tx.SaveSource(&source); err != nil {
					return nil, err
				}
				updated++
				continue
			}
			source.WatermarkInitialized = false
			source.LastSeenMsgID = 0
			source.AccountID = s.extAccountID()
			if err := tx.SaveSource(&source); err != nil {
				return nil, err
			}
			created++
		}
		return M{"applied": true, "sources_created": created, "sources_updated": updated, "pause_auto_repair": true}, nil
	})
	switch {
	case errors.Is(err, store.ErrPlanExpired):
		fail(w, 410, err)
		return
	case errors.Is(err, store.ErrPlanConflict), errors.Is(err, store.ErrPlanRevision):
		fail(w, 409, err)
		return
	case err != nil:
		fail(w, 400, err)
		return
	}
	if err := s.loadSettings(); err != nil {
		fail(w, 500, err)
		return
	}
	if s.poller != nil {
		s.poller.ReloadSources()
	}
	respondRaw(w, restoreReceipt)
}

func validationMatched(validation M, peerKey string) bool {
	raw, _ := json.Marshal(validation["matched_sources"])
	var aliases []map[string]any
	if json.Unmarshal(raw, &aliases) != nil {
		return false
	}
	for _, alias := range aliases {
		if key, _ := alias["peer_key"].(string); key == peerKey {
			return true
		}
	}
	return false
}

func restoreSource(alias map[string]any, account int64) store.Source {
	getInt64 := func(key string) int64 { value, _ := alias[key].(float64); return int64(value) }
	getBool := func(key string) bool { value, _ := alias[key].(bool); return value }
	getString := func(key string) string { value, _ := alias[key].(string); return value }
	return store.Source{
		AccountID: account, PeerKey: getString("peer_key"), PeerType: getString("peer_type"), RawPeerID: getInt64("raw_peer_id"),
		TDLChatArg: getString("tdl_chat_arg"), Title: getString("title"), Username: getString("username"),
		Enabled: getBool("enabled"), AutoWatch: getBool("auto_watch"), PollIntervalSec: maxInt64(getInt64("poll_interval_sec"), 300),
		TargetDir: getString("target_dir"), MediaMode: firstStr(getString("media_mode"), "flat"),
		NamingTemplate: getString("naming_template"), FilterRulesJSON: firstStr(getString("filter_rules_json"), "{}"),
		RoutingRulesJSON: firstStr(getString("routing_rules_json"), "{}"), ScopeJSON: firstStr(getString("scope_json"), "{}"),
		AdPolicyJSON: firstStr(getString("ad_policy_json"), "{}"),
	}
}

func saveSettingsJSON(tx *store.Tx, key string, value any) error {
	if value == nil {
		return errors.New("备份缺少 settings")
	}
	return tx.SaveSetting(store.Setting{Key: key, Value: mustJSON(value)})
}

func (s *Server) getStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now().Truncate(time.Hour)
	defaultFrom := now.AddDate(0, 0, -7)
	switch strings.ToLower(strings.TrimSpace(q.Get("range"))) {
	case "24h", "1d":
		defaultFrom = now.Add(-24 * time.Hour)
	case "14d":
		defaultFrom = now.AddDate(0, 0, -14)
	case "30d":
		defaultFrom = now.AddDate(0, 0, -30)
	case "90d":
		defaultFrom = now.AddDate(0, 0, -90)
	}
	from := parseStatsTime(q.Get("from"), defaultFrom)
	to := parseStatsTime(q.Get("to"), now.Add(time.Hour))
	if !to.After(from) {
		fail(w, 400, errors.New("to 必须大于 from"))
		return
	}
	sourceID, _ := strconv.ParseInt(q.Get("source_id"), 10, 64)
	bucket := firstStr(q.Get("bucket"), "day")
	rows, err := s.db.ListHourlyStats(r.Context(), from.Unix(), to.Unix(), sourceID)
	if err != nil {
		fail(w, 500, err)
		return
	}
	if len(rows) == 0 {
		rows, _ = s.db.ListCompletedHistoryStats(r.Context(), from.Unix(), to.Unix(), sourceID)
	}
	summary := store.StatsSummary{}
	buckets := map[int64]*store.StatsSummary{}
	sources := map[int64]*store.StatsSummary{}
	for _, row := range rows {
		summary.SourceID = row.SourceID
		summary.IngestedFiles += row.IngestedFiles
		summary.IngestedBytes += row.IngestedBytes
		summary.TransferDownloadBytes += row.TransferDownloadBytes
		summary.TransferUploadBytes += row.TransferUploadBytes
		summary.SuccessCount += row.SuccessCount
		summary.FailCount += row.FailCount
		key := bucketKey(row.BucketTS, bucket)
		cur := buckets[key]
		if cur == nil {
			cur = &store.StatsSummary{BucketTS: key, SourceID: row.SourceID}
			buckets[key] = cur
		}
		cur.IngestedFiles += row.IngestedFiles
		cur.IngestedBytes += row.IngestedBytes
		cur.TransferDownloadBytes += row.TransferDownloadBytes
		cur.TransferUploadBytes += row.TransferUploadBytes
		cur.SuccessCount += row.SuccessCount
		cur.FailCount += row.FailCount
		src := sources[row.SourceID]
		if src == nil {
			src = &store.StatsSummary{SourceID: row.SourceID}
			sources[row.SourceID] = src
		}
		src.IngestedFiles += row.IngestedFiles
		src.IngestedBytes += row.IngestedBytes
		src.SuccessCount += row.SuccessCount
		src.FailCount += row.FailCount
	}
	series := make([]store.StatsSummary, 0, len(buckets))
	for _, point := range buckets {
		series = append(series, *point)
	}
	sort.Slice(series, func(i, j int) bool { return series[i].BucketTS < series[j].BucketTS })
	top := make([]store.StatsSummary, 0, len(sources))
	for _, item := range sources {
		top = append(top, *item)
	}
	sort.Slice(top, func(i, j int) bool { return top[i].IngestedFiles > top[j].IngestedFiles })
	if len(top) > 10 {
		top = top[:10]
	}
	total := summary.SuccessCount + summary.FailCount
	rate := float64(0)
	if total > 0 {
		rate = float64(summary.SuccessCount) / float64(total)
	}
	elapsed := float64(to.Unix() - from.Unix())
	avg := float64(0)
	if elapsed > 0 {
		avg = float64(summary.TransferDownloadBytes) / elapsed
	}
	summaryPayload := M{
		"ingested_files": summary.IngestedFiles, "ingested_bytes": summary.IngestedBytes,
		"transfer_download_bytes": summary.TransferDownloadBytes, "transfer_upload_bytes": summary.TransferUploadBytes,
		"success_count": summary.SuccessCount, "fail_count": summary.FailCount,
		"success_rate": rate, "avg_bps": avg,
	}
	seriesPayload := make([]M, 0, len(series))
	for _, point := range series {
		seriesPayload = append(seriesPayload, M{
			"bucket_start": point.BucketTS, "ingested_files": point.IngestedFiles, "ingested_bytes": point.IngestedBytes,
			"transfer_download_bytes": point.TransferDownloadBytes, "transfer_upload_bytes": point.TransferUploadBytes,
			"success_count": point.SuccessCount, "fail_count": point.FailCount,
			"success_rate": successRate(point.SuccessCount, point.FailCount),
			"avg_bps":      float64(point.TransferDownloadBytes) / float64(maxInt64(int64(to.Sub(from).Seconds()), 1)),
		})
	}
	sourceTitles := map[int64]string{}
	if sources, err := s.db.AllSources(); err == nil {
		for _, source := range sources {
			sourceTitles[source.ID] = source.Title
		}
	}
	topPayload := make([]M, 0, len(top))
	for _, source := range top {
		topPayload = append(topPayload, M{
			"source_id": source.SourceID, "title": sourceTitles[source.SourceID],
			"ingested_files": source.IngestedFiles, "ingested_bytes": source.IngestedBytes,
		})
	}
	respond(w, M{"bucket": bucket, "from": from.Unix(), "to": to.Unix(), "coverage_start": from.Unix(), "summary": summaryPayload, "series": seriesPayload, "top_sources": topPayload}, nil)
}

func parseStatsTime(raw string, fallback time.Time) time.Time {
	if raw == "" {
		return fallback
	}
	if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(v, 0)
	}
	if v, err := time.Parse(time.RFC3339, raw); err == nil {
		return v
	}
	return fallback
}

func bucketKey(hourTS int64, bucket string) int64 {
	t := time.Unix(hourTS, 0).UTC()
	switch bucket {
	case "week":
		offset := int(t.Weekday()+6) % 7
		return t.AddDate(0, 0, -offset).Truncate(24 * time.Hour).Unix()
	case "month":
		return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location()).Unix()
	default:
		return t.Truncate(24 * time.Hour).Unix()
	}
}

type reportSchedule struct {
	Enabled            bool     `json:"enabled"`
	DailyEnabled       bool     `json:"daily_enabled"`
	WeeklyEnabled      bool     `json:"weekly_enabled"`
	SendHour           int      `json:"send_hour"`
	SendMinute         int      `json:"send_minute"`
	Timezone           string   `json:"timezone"`
	Channels           []string `json:"channels"`
	SendEmpty          bool     `json:"send_empty"`
	IncludeSourceNames bool     `json:"include_source_names"`
}

func defaultReportSchedule() reportSchedule {
	return reportSchedule{SendHour: 9, SendMinute: 0, Timezone: "Asia/Shanghai", Channels: []string{"default"}}
}

func (s *Server) getReportSchedule(w http.ResponseWriter, r *http.Request) {
	config := defaultReportSchedule()
	if err := s.db.AppSettingJSON("kgpuwn_vhzgoqs_hhvqla_k1", &config); err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, config, nil)
}

func (s *Server) putReportSchedule(w http.ResponseWriter, r *http.Request) {
	config := defaultReportSchedule()
	if err := decode(r, &config); err != nil {
		fail(w, 400, err)
		return
	}
	if config.SendHour < 0 || config.SendHour > 23 || config.SendMinute < 0 || config.SendMinute > 59 {
		fail(w, 400, errors.New("发送时间无效"))
		return
	}
	if _, err := time.LoadLocation(config.Timezone); err != nil {
		fail(w, 400, errors.New("时区无效"))
		return
	}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: "kgpuwn_vhzgoqs_hhvqla_k1", Value: mustJSON(config)})
	}); err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, config, nil)
}

func (s *Server) previewReport(w http.ResponseWriter, r *http.Request) {
	var input struct {
		PeriodKind         string `json:"period_kind"`
		IncludeSourceNames bool   `json:"include_source_names"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &input); err != nil {
			fail(w, 400, err)
			return
		}
	}
	kind := firstStr(input.PeriodKind, "daily")
	title, content, start, end, err := s.buildReport(r.Context(), kind, input.IncludeSourceNames)
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, M{"title": title, "content": content, "period_start": start, "period_end": end}, nil)
}

func (s *Server) sendReportNow(w http.ResponseWriter, r *http.Request) {
	var input struct {
		PeriodKind string `json:"period_kind"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &input); err != nil {
			fail(w, 400, err)
			return
		}
	}
	kind := firstStr(input.PeriodKind, "daily")
	config := defaultReportSchedule()
	if err := s.db.AppSettingJSON("kgpuwn_vhzgoqs_hhvqla_k1", &config); err != nil {
		fail(w, 500, err)
		return
	}
	title, content, start, end, err := s.buildReport(r.Context(), kind, config.IncludeSourceNames)
	if err != nil {
		fail(w, 500, err)
		return
	}
	profile := s.profileID()
	s.notifier.NotifyCompleted(notify.CompletedItem{Title: title, Channel: "download-report", FinalPath: "", Size: 0})
	s.notifier.NotifyAlert("completed", title, content, 0)
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveReportDelivery(profile, kind, start, "completed", true, 1, "")
	}); err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, M{
		"ok":           true,
		"sent":         int64(1),
		"profile_id":   profile,
		"period_kind":  kind,
		"period_start": start,
		"period_end":   end,
		"channel":      "completed",
		"title":        title,
		"content":      content,
	}, nil)
}

func (s *Server) buildReport(ctx context.Context, kind string, includeNames bool) (string, string, int64, int64, error) {
	loc := time.UTC
	if location, err := time.LoadLocation(s.reportTimezone()); err == nil {
		loc = location
	}
	start, end := store.ReportPeriod(time.Now(), kind == "weekly", loc)
	rows, err := s.db.ListHourlyStats(ctx, start.Unix(), end.Unix(), 0)
	if err != nil {
		return "", "", 0, 0, err
	}
	if len(rows) == 0 {
		rows, err = s.db.ListCompletedHistoryStats(ctx, start.Unix(), end.Unix(), 0)
		if err != nil {
			return "", "", 0, 0, err
		}
	}
	files, bytes, success, failed := int64(0), int64(0), int64(0), int64(0)
	bySource := map[int64]int64{}
	for _, row := range rows {
		files += row.IngestedFiles
		bytes += row.IngestedBytes
		success += row.SuccessCount
		failed += row.FailCount
		if row.SourceID > 0 && row.IngestedFiles > 0 {
			bySource[row.SourceID] += row.IngestedFiles
		}
	}
	name := "日报"
	if kind == "weekly" {
		name = "周报"
	}
	title := fmt.Sprintf("下载%s %s", name, start.Format("2006-01-02"))
	var out strings.Builder
	fmt.Fprintf(&out, "新增入库：%d 个文件\n入库容量：%d 字节\n成功率：%.1f%%\n", files, bytes, successRate(success, failed))
	if volumes := s.volumes(); len(volumes) > 0 {
		freeMB := uint64(0)
		for _, volume := range volumes {
			freeMB += volume.Free >> 20
		}
		fmt.Fprintf(&out, "NAS 剩余空间：%d MB\n", freeMB)
	}
	if includeNames && len(bySource) > 0 {
		titles := map[int64]string{}
		if sources, err := s.db.AllSources(); err == nil {
			for _, src := range sources {
				titles[src.ID] = src.Title
			}
		}
		var names []string
		for sid, cnt := range bySource {
			label := titles[sid]
			if label == "" {
				label = fmt.Sprintf("来源 #%d", sid)
			}
			names = append(names, fmt.Sprintf("%s(%d)", label, cnt))
		}
		sort.Strings(names)
		fmt.Fprintf(&out, "来源明细：%s\n", strings.Join(names, "、"))
	} else if !includeNames {
		out.WriteString("已隐藏文件路径、标题与消息说明。\n")
	}
	return title, out.String(), start.Unix(), end.Unix(), nil
}

func (s *Server) reportTimezone() string {
	config := defaultReportSchedule()
	if err := s.db.AppSettingJSON("kgpuwn_vhzgoqs_hhvqla_k1", &config); err != nil {
		return config.Timezone
	}
	return config.Timezone
}

func successRate(success, failed int64) float64 {
	if success+failed == 0 {
		return 0
	}
	return float64(success) / float64(success+failed) * 100
}

func accountFromSessions(ss *engine.Sessions) int64 {
	if ss == nil {
		return 0
	}
	return ss.UserID()
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func respondRaw(w http.ResponseWriter, raw json.RawMessage) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

var _ = multipart.FileHeader{}
var _ = os.Getenv

func hashRequestOrPanic(v any) string {
	raw, err := store.HashRequest(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func normalizeImportItem(item taskImportItem) taskImportItem {
	if item.Status == "" {
		item.Status = "valid"
	}
	item.Result = item.Status
	if item.URL == "" && item.Link != "" {
		item.URL = item.Link
	}
	item.Reason = item.Error
	return item
}

func (s *Server) markImportDuplicates(account int64, items []taskImportItem) {
	for i := range items {
		if items[i].Status != "valid" {
			continue
		}
		link, err := parseOneTelegramLink(items[i].Link)
		if err != nil {
			items[i].Status = "invalid"
			items[i].Error = err.Error()
			continue
		}
		peerKey := s.resolveImportPeerKey(link)
		downloaded, downloadedErr := s.db.FindDownloaded(account, peerKey, link.MsgID)
		activeTasks, activeErr := s.db.ListActiveTasksByPeerMsg(account, peerKey, link.MsgID)
		if downloadedErr == nil && downloaded.ID > 0 || activeErr == nil && len(activeTasks) > 0 {
			items[i].Status = "duplicate"
		}
	}
}

func (s *Server) resolveImportPeerKey(link ParsedLink) string {
	if d := findDialogByID(link, s.db); d != nil && d.PeerKey != "" {
		return d.PeerKey
	}
	if sources, err := s.db.AllSources(); err == nil {
		for _, src := range sources {
			if (link.ChannelID > 0 && src.RawPeerID == link.ChannelID) ||
				(link.Username != "" && strings.EqualFold(src.Username, link.Username)) {
				return src.PeerKey
			}
		}
	}
	if link.ChannelID > 0 {
		return engine.FormatPeerKey("channel", link.ChannelID)
	}
	return "@" + link.Username
}

func (s *Server) profileID() string {
	if s.sessions != nil {
		return fmt.Sprintf("%d", s.sessions.UserID())
	}
	return "main"
}

func findDialogByID(link ParsedLink, db *store.Store) *store.Dialog {
	dialogs, err := db.Dialogs()
	if err != nil {
		return nil
	}
	for index := range dialogs {
		if (link.ChannelID > 0 && dialogs[index].RawPeerID == link.ChannelID) ||
			(link.Username != "" && strings.EqualFold(dialogs[index].Username, link.Username)) {
			return &dialogs[index]
		}
	}
	return nil
}
