package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type scanView struct {
	store.ScanJob
	Progress float64                         `json:"progress"`
	Skipped  map[ruleengine.SkipReason]int64 `json:"skipped"`
}

func scanInfo(j store.ScanJob) scanView {
	var req scanner.Request
	_ = json.Unmarshal([]byte(j.ParamsJSON), &req)
	start := max(0, req.FromID-1)
	var progress float64
	if j.Status == "completed" {
		progress = 100
	} else if j.UpperBoundMsgID > start {
		progress = 100 * float64(max(0, j.CursorMsgID-start)) / float64(j.UpperBoundMsgID-start)
	}
	return scanView{j, progress, scanner.SkipReasons(j)}
}

func (s *Server) listScans(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.db.AllScans()
	items := make([]scanView, 0, len(jobs))
	for _, j := range jobs {
		items = append(items, scanInfo(j))
	}
	respond(w, M{"items": items, "total": len(items)}, err)
}

func (s *Server) startScan(w http.ResponseWriter, r *http.Request) {
	if s.sessions == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	var in struct {
		SourceID          int64  `json:"source_id"`
		Mode              string `json:"mode"`
		FromID            int64  `json:"from_id"`
		ToID              int64  `json:"to_id"`
		FromDate          int64  `json:"from_date"`
		ToDate            int64  `json:"to_date"`
		Recent            int64  `json:"recent"`
		PreviewFromID     int64  `json:"preview_from_id"`
		PreviewUpperBound int64  `json:"preview_upper_bound"`
	}
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	if in.SourceID < 1 || in.Mode == "date_range" && (in.FromDate < 0 || in.ToDate <= 0) {
		fail(w, 400, errors.New("来源编号或日期无效"))
		return
	}
	req := scanner.Request{
		SourceID:          in.SourceID,
		Mode:              in.Mode,
		FromID:            in.FromID,
		ToID:              in.ToID,
		FromDate:          in.FromDate,
		ToDate:            in.ToDate,
		Recent:            in.Recent,
		PreviewFromID:     in.PreviewFromID,
		PreviewUpperBound: in.PreviewUpperBound,
	}
	if r.URL.Path == "/api/scans/preview" {
		p, err := s.scanner.PreviewScan(r.Context(), req)
		if p.Skipped == nil {
			p.Skipped = map[ruleengine.SkipReason]int64{}
		}
		respond(w, M{
			"scanned":            p.Scanned,
			"matched":            p.Matched,
			"bytes":              p.Bytes,
			"skipped":            p.Skipped,
			"from_id":            p.FromID,
			"upper_bound_msg_id": p.UpperBoundMsgID,
			"sampled":            p.Sampled,
			"rule":               p.Rule,
		}, err)
		return
	}
	id, err := s.scanner.StartScan(r.Context(), req)
	if err != nil {
		fail(w, 400, err)
		return
	}
	j, err := s.db.ScanJob(id)
	if err == nil {
		s.scanEvent(j)
	}
	respond(w, scanInfo(j), err)
}

func (s *Server) controlScan(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	var err error
	switch r.PathValue("action") {
	case "pause":
		err = s.scanner.PauseScan(r.Context(), id)
	case "resume":
		if s.sessions == nil {
			fail(w, 409, engine.ErrOffline)
			return
		}
		err = s.scanner.ResumeScan(r.Context(), id)
	case "cancel":
		err = s.scanner.CancelScan(r.Context(), id)
	default:
		err = errors.New("不支持的扫描操作")
	}
	if err == nil {
		if j, e := s.db.ScanJob(id); e == nil {
			s.scanEvent(j)
		}
	}
	respond(w, nil, err)
}
